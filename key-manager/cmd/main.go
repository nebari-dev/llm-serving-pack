package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"log/slog"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"k8s.io/client-go/rest"
	"sigs.k8s.io/controller-runtime/pkg/client"

	llmv1alpha1 "github.com/nebari-dev/llm-serving-pack/operator/api/v1alpha1"

	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/api"
	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/audit"
	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/identity"
	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/limits"
	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/models"
	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/secrets"
	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/ui"
	"github.com/nebari-dev/llm-serving-pack/shared/oidc"
	"github.com/nebari-dev/llm-serving-pack/shared/openmeterapi"
	"github.com/nebari-dev/llm-serving-pack/shared/spend"
)

func main() {
	// 1. Parse config from env vars.
	apiKeysNamespace := getEnvOrDefault("LLM_API_KEYS_NAMESPACE", "llm-api-keys")
	groupsClaim := getEnvOrDefault("LLM_OIDC_GROUPS_CLAIM", "groups")
	groupForm, err := oidc.ParseGroupForm(os.Getenv("LLM_OIDC_GROUPS_CLAIM_FORM"))
	if err != nil {
		log.Fatalf("invalid LLM_OIDC_GROUPS_CLAIM_FORM: %v", err)
	}
	auditIntervalStr := getEnvOrDefault("LLM_AUDIT_INTERVAL", "5m")
	oidcUserinfoURL := os.Getenv("LLM_OIDC_USERINFO_URL") // optional
	listenAddr := getEnvOrDefault("LLM_LISTEN_ADDR", ":8080")
	devUser := getEnvOrDefault("LLM_DEV_USER", "dev")
	devGroups := splitAndTrim(getEnvOrDefault("LLM_DEV_GROUPS", "llm"))
	// Gateway sign-in: the gateway signs people in and forwards their access
	// token, which the key manager checks (authFromEnv). Fails closed.
	auth, err := authFromEnv(os.Getenv)
	if err != nil {
		log.Fatal(err)
	}
	// The built web app (frontend/dist) and the chart's runtime config.json.
	// Empty LLM_UI_DIR serves the API only.
	uiDir := os.Getenv("LLM_UI_DIR")
	uiConfigFile := os.Getenv("LLM_UI_CONFIG_FILE")
	// The ConfigMap, in the key manager's own namespace, where each person's
	// current groups and username are recorded (the chart's
	// <fullname>-identities). Unset: nothing is recorded.
	identitiesConfigMap := os.Getenv("LLM_IDENTITIES_CONFIGMAP")
	// Spend limits (P8, P9): the limits API is served only when enabled.
	// The limits live in a ConfigMap in the key manager's own namespace (the
	// chart's <fullname>-limits); the admin routes need one of the admin
	// groups, compared in the configured group form.
	limitsEnabled := strings.EqualFold(os.Getenv("LLM_LIMITS_ENABLED"), "true")
	limitsAdminGroups := splitAndTrim(getEnvOrDefault("LLM_LIMITS_ADMIN_GROUPS", "llm-usage-admins"))
	limitsConfigMap := os.Getenv("LLM_LIMITS_CONFIGMAP")
	if limitsEnabled && limitsConfigMap == "" {
		log.Fatal("LLM_LIMITS_CONFIGMAP is required when LLM_LIMITS_ENABLED=true")
	}

	auditInterval, err := time.ParseDuration(auditIntervalStr)
	if err != nil {
		log.Fatalf("invalid LLM_AUDIT_INTERVAL %q: %v", auditIntervalStr, err)
	}

	logger := slog.Default()

	// OpenTelemetry from the OTEL_* variables; with no endpoint, or an
	// unreachable one, nothing waits on it.
	shutdownTelemetry := setupTelemetry(context.Background(), logger)

	// 2. Set up K8s client with LLMModel scheme registered.
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		log.Fatalf("adding client-go scheme: %v", err)
	}
	if err := llmv1alpha1.AddToScheme(scheme); err != nil {
		log.Fatalf("adding LLM scheme: %v", err)
	}

	cfg, err := rest.InClusterConfig()
	if err != nil {
		log.Fatalf("getting in-cluster config: %v", err)
	}

	k8sClient, err := client.New(cfg, client.Options{Scheme: scheme})
	if err != nil {
		log.Fatalf("creating k8s client: %v", err)
	}

	// 3. Create components.
	watcher := models.NewWatcher(k8sClient, models.WithGroupForm(groupForm))
	secretsMgr := secrets.NewManager(k8sClient, apiKeysNamespace)
	handler := api.NewHandler(watcher, secretsMgr, logger)

	// 4. Set up context with signal handling for graceful shutdown.
	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	// 5. Initial model sync.
	if err := watcher.Sync(ctx); err != nil {
		log.Printf("initial model sync failed (will retry): %v", err)
	}

	// 6. Start periodic model sync every 30s.
	go func() {
		ticker := time.NewTicker(30 * time.Second)
		defer ticker.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-ticker.C:
				if err := watcher.Sync(ctx); err != nil {
					logger.Error("model sync failed", "error", err)
				}
			}
		}
	}()

	// The record of each person's current groups and username (P17): the
	// auth middleware writes it, the key-owner lookup reads it.
	var names identity.Recorder
	if identitiesConfigMap != "" {
		names = identity.NewConfigMapRecorder(k8sClient, apiKeysNamespace, identitiesConfigMap, time.Now)
		logger.Info("recording current groups and usernames", "configMap", apiKeysNamespace+"/"+identitiesConfigMap)
	}

	startCustomerSync(ctx, secretsMgr, logger)
	startIdentityLookup(ctx, secretsMgr, names, logger)

	var limitsHandler *limits.Handler
	if limitsEnabled {
		// k8sClient reads the API server directly, so an admin's write is
		// read back at once.
		store := limits.NewConfigMapStore(k8sClient, apiKeysNamespace, limitsConfigMap)
		var costs spend.Costs
		if url := os.Getenv("LLM_OPENMETER_URL"); url != "" {
			costs = spend.NewOpenMeter(openmeterapi.New(url, os.Getenv("LLM_OPENMETER_TOKEN"), &http.Client{Timeout: 10 * time.Second}))
		} else {
			logger.Error("limits enabled without LLM_OPENMETER_URL: GET /api/limits/me answers 503")
		}
		limitsHandler = limits.NewHandler(store, costs, names, limitsAdminGroups, groupForm, time.Now)
		logger.Info("limits API enabled", "configMap", apiKeysNamespace+"/"+limitsConfigMap, "adminGroups", limitsAdminGroups)
	} else {
		logger.Info("limits API disabled: LLM_LIMITS_ENABLED is not true")
	}

	// 7. Start audit if userinfo URL is configured.
	if oidcUserinfoURL != "" {
		lookup := makeUserinfoLookup(oidcUserinfoURL)
		auditor := audit.NewAuditor(watcher, secretsMgr, lookup, groupForm, auditInterval, logger)
		go auditor.Start(ctx)
		logger.Info("audit loop started", "interval", auditInterval, "userinfo_url", oidcUserinfoURL)
	} else {
		logger.Info("audit loop disabled: LLM_OIDC_USERINFO_URL not set")
	}

	// 8. Set up HTTP mux and routes: the API, and the web app when built in.
	mux := newMux(handler, limitsHandler)
	if uiDir != "" {
		mux.Handle("/", ui.Handler(uiDir, uiConfigFile))
		logger.Info("serving the web app", "dir", uiDir, "configFile", uiConfigFile)
	} else {
		logger.Info("web app not served: LLM_UI_DIR is not set")
	}

	// Apply auth middleware only to /api/ routes.
	authConfig := api.AuthConfig{
		GroupsClaim: groupsClaim,
		DevMode:     auth.dev,
		Logger:      logger,
		Recorder:    names,
	}
	var validator *oidc.Validator
	if auth.dev {
		authConfig.DevIdentity = api.UserInfo{
			Username: devUser,
			Name:     devUser,
			Email:    devUser + "@local",
			Groups:   devGroups,
		}
		logger.Warn("LLM_DEV_MODE is enabled: auth is bypassed and a fixed identity is injected; never enable this in a real deployment",
			"username", devUser, "groups", devGroups)
	} else {
		cfg := auth.validator
		cfg.Logger = logger
		validator = oidc.New(cfg)
		authConfig.Validator = validator
		logger.Info("sign-in: tokens the gateway forwards", "issuer", cfg.Issuer, "clientID", cfg.ClientID, "keysURL", cfg.KeysURL, "trustedClients", cfg.Trusted)
	}
	apiHandler := api.SameOriginWrites(api.AuthMiddleware(authConfig)(mux))

	finalHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			apiHandler.ServeHTTP(w, r)
		} else {
			mux.ServeHTTP(w, r)
		}
	})

	srv := &http.Server{
		Addr:         listenAddr,
		Handler:      finalHandler,
		ReadTimeout:  15 * time.Second,
		WriteTimeout: 30 * time.Second,
		IdleTimeout:  60 * time.Second,
	}

	// Shut down the HTTP server when the context is cancelled. main waits
	// for this to finish (stopped), since ListenAndServe returns as soon as
	// Shutdown starts.
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		<-ctx.Done()
		shutdownCtx, shutdownCancel := context.WithTimeout(context.Background(), 10*time.Second)
		defer shutdownCancel()
		if err := srv.Shutdown(shutdownCtx); err != nil {
			logger.Error("http server shutdown error", "error", err)
		}
		// Stop the validator's background JWKS refresh goroutine.
		if validator != nil {
			validator.Stop()
		}
		// Flush pending spans, never waiting long on a collector.
		telemetryCtx, telemetryCancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer telemetryCancel()
		shutdownTelemetry(telemetryCtx)
	}()

	log.Printf("key-manager listening on %s", listenAddr)
	if err := srv.ListenAndServe(); err != nil && err != http.ErrServerClosed {
		log.Fatalf("http server error: %v", err)
	}
	<-stopped
}

// newMux registers the key API and, when limitsHandler is not nil (limits
// enabled), the limits API. With limits off the limits routes answer 404, as
// does any other /api/ path, even when the web app is served at "/". main
// serves every /api/ route of it behind api.AuthMiddleware.
func newMux(handler *api.Handler, limitsHandler *limits.Handler) *http.ServeMux {
	mux := http.NewServeMux()
	handler.RegisterRoutes(mux)
	if limitsHandler != nil {
		limitsHandler.RegisterRoutes(mux)
	}
	mux.Handle("/api/", http.NotFoundHandler())
	return mux
}

// getEnvOrDefault returns the value of the named environment variable, or
// the provided default if the variable is not set or is empty.
func getEnvOrDefault(key, defaultVal string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return defaultVal
}

// parseTrustedClients reads LLM_TRUSTED_CLIENTS: the JSON of the chart's
// auth.trustedClients, a list of {clientId, audience}. Empty means none. An
// unknown field or an entry missing either value is an error, so a typo fails
// startup instead of silently trusting nobody (or the wrong client).
func parseTrustedClients(s string) ([]oidc.TrustedClient, error) {
	if strings.TrimSpace(s) == "" {
		return nil, nil
	}
	dec := json.NewDecoder(strings.NewReader(s))
	dec.DisallowUnknownFields()
	var out []oidc.TrustedClient
	if err := dec.Decode(&out); err != nil {
		return nil, fmt.Errorf("not a JSON list of {clientId, audience}: %w", err)
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return nil, errors.New("trailing data after the JSON list")
	}
	for i, tc := range out {
		if tc.ClientID == "" || tc.Audience == "" {
			return nil, fmt.Errorf("entry %d needs both clientId and audience", i)
		}
	}
	return out, nil
}

// splitAndTrim splits a comma-separated list, trimming whitespace and dropping
// empty entries. Used for LLM_DEV_GROUPS.
func splitAndTrim(s string) []string {
	parts := strings.Split(s, ",")
	out := make([]string, 0, len(parts))
	for _, p := range parts {
		if v := strings.TrimSpace(p); v != "" {
			out = append(out, v)
		}
	}
	return out
}

// makeUserinfoLookup returns a UserGroupsLookup that calls the OIDC userinfo endpoint.
// For v0.1 this is a stub that returns an error so the auditor skips revocation
// safely until token exchange is implemented.
func makeUserinfoLookup(userinfoURL string) audit.UserGroupsLookup {
	return func(ctx context.Context, username string) ([]string, error) {
		// TODO: Implement OIDC userinfo lookup.
		// This requires either:
		//   1. A service account token that can query the Keycloak admin API.
		//   2. Token exchange to obtain a token for the user.
		// Returning an error causes the auditor to skip revocation (fail-safe).
		return nil, fmt.Errorf("userinfo lookup not yet implemented (url: %s, user: %s)", userinfoURL, username)
	}
}
