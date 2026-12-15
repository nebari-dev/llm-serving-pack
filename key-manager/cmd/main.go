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
	"net/url"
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
	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/lastused"
	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/limits"
	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/models"
	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/myusage"
	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/secrets"
	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/usageproxy"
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
	devMode := strings.EqualFold(os.Getenv("LLM_DEV_MODE"), "true")
	devUser := getEnvOrDefault("LLM_DEV_USER", "dev")
	devGroups := splitAndTrim(getEnvOrDefault("LLM_DEV_GROUPS", "llm"))
	// Model B (SPA-managed Keycloak): the key-manager verifies bearer tokens
	// against the realm's JWKS. keycloakURL is the internal cluster URL used to
	// fetch JWKS; keycloakIssuerURL (optional) is the external URL embedded in
	// tokens as `iss` and defaults to keycloakURL when unset.
	keycloakURL := os.Getenv("LLM_KEYCLOAK_URL")
	keycloakRealm := getEnvOrDefault("LLM_KEYCLOAK_REALM", "nebari")
	keycloakIssuerURL := os.Getenv("LLM_KEYCLOAK_ISSUER_URL")
	// Optional: pin the accepted token's `azp` to the SPA client ID. The nebari
	// realm is shared, so leaving this unset accepts any client's token in the
	// realm; set it to reject tokens minted for other clients.
	keycloakSPAClientID := os.Getenv("LLM_KEYCLOAK_SPA_CLIENT_ID")
	// Further clients whose tokens are accepted, by azp and aud together, on
	// the model list and limits routes only (the chart's auth.trustedClients).
	trustedClients, err := parseTrustedClients(os.Getenv("LLM_TRUSTED_CLIENTS"))
	if err != nil {
		log.Fatalf("invalid LLM_TRUSTED_CLIENTS: %v", err)
	}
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
	// Who may call the admin routes, such as GET /api/admin/models (the
	// chart's keyManager.adminGroups). The default is the group the usage
	// console and the limits admin routes use.
	adminGroups := splitAndTrim(getEnvOrDefault("LLM_ADMIN_GROUPS", "llm-usage-admins"))
	// My usage (GET /api/usage/me): each person's own spend this month, read
	// from OpenMeter by the meters' subject key. The chart turns it on only
	// where the meters carry that key; LLM_MY_USAGE_AGENTS says they also
	// carry the agent key.
	// Each key's last use, read from OpenMeter's llm_requests meter (#388).
	keysLastUsed := strings.EqualFold(os.Getenv("LLM_KEYS_LAST_USED"), "true")
	if keysLastUsed && os.Getenv("LLM_OPENMETER_URL") == "" {
		log.Fatal("LLM_KEYS_LAST_USED=true needs LLM_OPENMETER_URL")
	}
	myUsageEnabled := strings.EqualFold(os.Getenv("LLM_MY_USAGE_ENABLED"), "true")
	myUsageAgents := strings.EqualFold(os.Getenv("LLM_MY_USAGE_AGENTS"), "true")
	if myUsageEnabled && os.Getenv("LLM_OPENMETER_URL") == "" {
		log.Fatal("LLM_OPENMETER_URL is required when LLM_MY_USAGE_ENABLED=true")
	}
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
	handler := api.NewHandler(watcher, secretsMgr, logger).WithAdminGroups(adminGroups, groupForm)
	if keysLastUsed {
		handler.WithLastUsed(lastused.NewOpenMeter(openmeterapi.New(os.Getenv("LLM_OPENMETER_URL"), os.Getenv("LLM_OPENMETER_TOKEN"), &http.Client{Timeout: 10 * time.Second})))
		logger.Info("keys' last use read from OpenMeter")
	}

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
		handler.WithOwnerRecords(names)
		logger.Info("recording current groups and usernames", "configMap", apiKeysNamespace+"/"+identitiesConfigMap)
	}

	startCustomerSync(ctx, secretsMgr, logger)
	startExpirySweep(ctx, secretsMgr, logger)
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
		if url := os.Getenv("LLM_OPENMETER_URL"); url != "" {
			// Spend-limit refusals per person, from llm_requests' limit key.
			limitsHandler.WithRefusals(limits.OpenMeterRefusals{OM: openmeterapi.New(url, os.Getenv("LLM_OPENMETER_TOKEN"), &http.Client{Timeout: 10 * time.Second})})
		}
		// Each limit checker pod's counts, for GET /api/limits/checkers.
		if addr := os.Getenv("LLM_LIMIT_CHECKER_STATUS"); addr != "" {
			c, err := limits.NewDNSCheckers(addr)
			if err != nil {
				log.Fatalf("LLM_LIMIT_CHECKER_STATUS: %v", err)
			}
			limitsHandler.WithCheckers(c)
		}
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

	// The web app's usage pages call the usage API under /api/v1/ here.
	var usageAPI http.Handler
	if raw := os.Getenv("LLM_USAGE_API_URL"); raw != "" {
		target, err := url.Parse(raw)
		if err != nil || target.Host == "" || (target.Scheme != "http" && target.Scheme != "https") {
			log.Fatalf("LLM_USAGE_API_URL %q is not an http(s) URL", raw)
		}
		usageAPI = usageproxy.New(target, logger)
		logger.Info("usage API passed on", "prefix", usageproxy.Prefix, "target", raw)
	} else {
		logger.Info("no usage API: LLM_USAGE_API_URL not set")
	}

	// 8. Set up HTTP mux and routes. The key-manager is API-only; the React UI
	// is served by a separate nginx image that reverse-proxies /api here.
	var myUsageHandler *myusage.Handler
	if myUsageEnabled {
		om := spend.NewOpenMeter(openmeterapi.New(os.Getenv("LLM_OPENMETER_URL"), os.Getenv("LLM_OPENMETER_TOKEN"), &http.Client{Timeout: 10 * time.Second}))
		myUsageHandler = myusage.NewHandler(om, secretsMgr, myUsageAgents, time.Now)
		logger.Info("my usage API enabled", "agents", myUsageAgents)
	}

	mux := newMux(handler, limitsHandler, myUsageHandler, usageAPI)

	// Apply auth middleware only to /api/ routes.
	authConfig := api.AuthConfig{
		GroupsClaim: groupsClaim,
		DevMode:     devMode,
		Logger:      logger,
		Recorder:    names,
	}
	var validator *oidc.Validator
	if devMode {
		authConfig.DevIdentity = api.UserInfo{
			Username: devUser,
			Name:     devUser,
			Email:    devUser + "@local",
			Groups:   devGroups,
		}
		logger.Warn("LLM_DEV_MODE is enabled: auth is bypassed and a fixed identity is injected; never enable this in a real deployment",
			"username", devUser, "groups", devGroups)
	} else {
		if keycloakURL == "" {
			log.Fatal("LLM_KEYCLOAK_URL is required unless LLM_DEV_MODE=true")
		}
		// Keys come from the in-cluster Keycloak URL; tokens carry the external
		// one (LLM_KEYCLOAK_ISSUER_URL) as their issuer when the two differ.
		issuerBase := keycloakIssuerURL
		if issuerBase == "" {
			issuerBase = keycloakURL
		}
		validator = oidc.New(oidc.Config{
			KeysURL:  strings.TrimSuffix(keycloakURL, "/") + "/realms/" + keycloakRealm + "/protocol/openid-connect/certs",
			Issuer:   strings.TrimSuffix(issuerBase, "/") + "/realms/" + keycloakRealm,
			ClientID: keycloakSPAClientID,
			Trusted:  trustedClients,
			Logger:   logger,
		})
		authConfig.Validator = validator
		if keycloakSPAClientID == "" {
			logger.Warn("LLM_KEYCLOAK_SPA_CLIENT_ID not set: accepting tokens from any client in the realm (azp is not pinned)")
		}
		logger.Info("bearer-token auth enabled", "keycloakURL", keycloakURL, "realm", keycloakRealm, "azpPinned", keycloakSPAClientID != "", "trustedClients", trustedClients)
	}
	authMW := api.AuthMiddleware(authConfig)

	finalHandler := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if strings.HasPrefix(r.URL.Path, "/api/") {
			authMW(mux).ServeHTTP(w, r)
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
// enabled), the limits API. With limits off the limits routes answer 404.
// When usageAPI is not nil (the install has the usage API) it answers every
// GET under usageproxy.Prefix; without it those are 404.
// main serves every /api/ route of it behind api.AuthMiddleware.
func newMux(handler *api.Handler, limitsHandler *limits.Handler, myUsageHandler *myusage.Handler, usageAPI http.Handler) *http.ServeMux {
	mux := http.NewServeMux()
	handler.RegisterRoutes(mux)
	if limitsHandler != nil {
		limitsHandler.RegisterRoutes(mux)
	}
	if myUsageHandler != nil {
		myUsageHandler.RegisterRoutes(mux)
	}
	if usageAPI != nil {
		// The usage API is read-only.
		mux.Handle("GET "+usageproxy.Prefix, usageAPI)
	}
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
