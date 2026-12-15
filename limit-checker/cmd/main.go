// Command limit-checker is the pack's spend-limit external processor
// (contract P11): a gRPC ext_proc server that Envoy asks, with the request
// headers of each model call, whether the caller is over their limit.
package main

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"log/slog"
	"net"
	"net/http"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	"google.golang.org/grpc"
	"k8s.io/apimachinery/pkg/runtime"
	clientgoscheme "k8s.io/client-go/kubernetes/scheme"
	"sigs.k8s.io/controller-runtime/pkg/client"
	kubeconfig "sigs.k8s.io/controller-runtime/pkg/client/config"

	"github.com/nebari-dev/llm-serving-pack/limit-checker/internal/check"
	"github.com/nebari-dev/llm-serving-pack/limit-checker/internal/extproc"
	"github.com/nebari-dev/llm-serving-pack/limit-checker/internal/sources"
	"github.com/nebari-dev/llm-serving-pack/limit-checker/internal/spendcache"
	"github.com/nebari-dev/llm-serving-pack/shared/checkerstatus"
	"github.com/nebari-dev/llm-serving-pack/shared/oidc"
	"github.com/nebari-dev/llm-serving-pack/shared/openmeterapi"
	"github.com/nebari-dev/llm-serving-pack/shared/spend"
)

// Defaults for the settings below.
const (
	defaultListenAddr     = ":9002"
	defaultHealthAddr     = ":8081"
	defaultMessageTimeout = 200 * time.Millisecond // Envoy's ext_proc default
	defaultSpendRefresh   = 30 * time.Second
	defaultOwnerTTL       = 5 * time.Minute
	// defaultOwnerNegativeTTL keeps an unknown key's answer briefly, so a
	// key minted moments ago is soon limited as its owner.
	defaultOwnerNegativeTTL = 10 * time.Second
	// minMessageTimeout keeps the owner lookup's share of it usable.
	minMessageTimeout = 20 * time.Millisecond
	// openMeterTimeout bounds one OpenMeter request of a spend refresh.
	openMeterTimeout = 10 * time.Second
	// shutdownTimeout bounds the graceful stop and the telemetry flush (C5).
	shutdownTimeout = 5 * time.Second
)

// config is the checker's settings, read from the environment.
type config struct {
	ListenAddr      string         // LLM_LISTEN_ADDR: the gRPC ext_proc port
	HealthAddr      string         // LLM_HEALTH_ADDR: /healthz and /readyz
	LogLevel        slog.Level     // LLM_LOG_LEVEL: debug, info, warn, error
	LimitsNamespace string         // LLM_LIMITS_NAMESPACE
	LimitsConfigMap string         // LLM_LIMITS_CONFIGMAP: the chart's <fullname>-limits
	KeyOwnersURL    string         // LLM_KEY_OWNERS_URL: the key manager's internal base URL
	OpenMeterURL    string         // LLM_OPENMETER_URL
	OpenMeterToken  string         // LLM_OPENMETER_TOKEN, optional
	GroupForm       oidc.GroupForm // LLM_OIDC_GROUPS_CLAIM_FORM, as the key manager reads it
	MessageTimeout  time.Duration  // LLM_EXTPROC_MESSAGE_TIMEOUT: the extension policy's messageTimeout
	SpendRefresh    time.Duration  // LLM_SPEND_REFRESH
	OwnerTTL        time.Duration  // LLM_OWNER_TTL
	OwnerNegTTL     time.Duration  // LLM_OWNER_NEGATIVE_TTL
}

// loadConfig reads the settings with getenv. It never returns a secret in
// an error.
func loadConfig(getenv func(string) string) (config, error) {
	or := func(key, def string) string {
		if v := strings.TrimSpace(getenv(key)); v != "" {
			return v
		}
		return def
	}
	c := config{
		ListenAddr:      or("LLM_LISTEN_ADDR", defaultListenAddr),
		HealthAddr:      or("LLM_HEALTH_ADDR", defaultHealthAddr),
		LimitsNamespace: strings.TrimSpace(getenv("LLM_LIMITS_NAMESPACE")),
		LimitsConfigMap: strings.TrimSpace(getenv("LLM_LIMITS_CONFIGMAP")),
		KeyOwnersURL:    strings.TrimSpace(getenv("LLM_KEY_OWNERS_URL")),
		OpenMeterURL:    strings.TrimSpace(getenv("LLM_OPENMETER_URL")),
		OpenMeterToken:  getenv("LLM_OPENMETER_TOKEN"),
	}
	var errs []error
	for _, r := range []struct{ key, v string }{
		{"LLM_LIMITS_NAMESPACE", c.LimitsNamespace},
		{"LLM_LIMITS_CONFIGMAP", c.LimitsConfigMap},
		{"LLM_KEY_OWNERS_URL", c.KeyOwnersURL},
		{"LLM_OPENMETER_URL", c.OpenMeterURL},
	} {
		if r.v == "" {
			errs = append(errs, fmt.Errorf("%s is required", r.key))
		}
	}
	if err := c.LogLevel.UnmarshalText([]byte(or("LLM_LOG_LEVEL", "info"))); err != nil {
		errs = append(errs, fmt.Errorf("LLM_LOG_LEVEL: %w", err))
	}
	var err error
	if c.GroupForm, err = oidc.ParseGroupForm(getenv("LLM_OIDC_GROUPS_CLAIM_FORM")); err != nil {
		errs = append(errs, fmt.Errorf("LLM_OIDC_GROUPS_CLAIM_FORM: %w", err))
	}
	durations := []struct {
		key string
		def time.Duration
		min time.Duration
		dst *time.Duration
	}{
		{"LLM_EXTPROC_MESSAGE_TIMEOUT", defaultMessageTimeout, minMessageTimeout, &c.MessageTimeout},
		// Both must be positive: the spend cache's ticker panics on zero,
		// and a zero owner TTL would look up every API-key call.
		{"LLM_SPEND_REFRESH", defaultSpendRefresh, time.Second, &c.SpendRefresh},
		{"LLM_OWNER_TTL", defaultOwnerTTL, time.Second, &c.OwnerTTL},
		{"LLM_OWNER_NEGATIVE_TTL", defaultOwnerNegativeTTL, time.Second, &c.OwnerNegTTL},
	}
	for _, d := range durations {
		v := or(d.key, d.def.String())
		parsed, err := time.ParseDuration(v)
		switch {
		case err != nil:
			errs = append(errs, fmt.Errorf("%s: %w", d.key, err))
		case parsed < d.min:
			errs = append(errs, fmt.Errorf("%s is %s; it must be at least %s", d.key, parsed, d.min))
		default:
			*d.dst = parsed
		}
	}
	return c, errors.Join(errs...)
}

// lookupTimeout is how long one key-owners request may take: a quarter
// less than the extension policy's messageTimeout, so a slow key manager
// fails that check open (owner_lookup) before Envoy gives up on the check,
// leaving the rest for the decision and the gRPC round trip.
func lookupTimeout(messageTimeout time.Duration) time.Duration {
	return messageTimeout - messageTimeout/4
}

func main() {
	cfg, err := loadConfig(os.Getenv)
	if err != nil {
		log.Fatalf("limit-checker: %v", err)
	}
	logger := slog.New(slog.NewJSONHandler(os.Stderr, &slog.HandlerOptions{Level: cfg.LogLevel}))
	slog.SetDefault(logger)

	ctx, cancel := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer cancel()

	tel := setupTelemetry(ctx, logger)
	defer func() {
		sctx, scancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer scancel()
		if err := tel.shutdown(sctx); err != nil {
			logger.Warn("telemetry shutdown did not finish", "error", err)
		}
	}()

	kube, err := newKubeClient()
	if err != nil {
		logger.Error("creating the Kubernetes client failed", "error", err)
		os.Exit(1)
	}

	limitsSrc := sources.NewLimits(kube, cfg.LimitsNamespace, cfg.LimitsConfigMap)
	go limitsSrc.Run(ctx)

	costs := spend.NewOpenMeter(openmeterapi.New(cfg.OpenMeterURL, cfg.OpenMeterToken, &http.Client{Timeout: openMeterTimeout}))
	cache := &spendcache.Cache{Costs: costs, Every: cfg.SpendRefresh}
	go cache.Run(ctx)

	owners := &sources.Owners{
		BaseURL:     cfg.KeyOwnersURL,
		HTTP:        &http.Client{Timeout: lookupTimeout(cfg.MessageTimeout)},
		TTL:         cfg.OwnerTTL,
		NegativeTTL: cfg.OwnerNegTTL,
	}

	metrics, err := extproc.NewMetrics(tel.meters, tel.tracers, cache.Age)
	if err != nil {
		logger.Error("creating the limit metrics failed", "error", err)
		os.Exit(1)
	}
	checker := &check.Checker{Limits: limitsSrc, Spend: cache, Owners: owners, Form: cfg.GroupForm}

	grpcSrv := grpc.NewServer()
	extprocv3.RegisterExternalProcessorServer(grpcSrv, extproc.NewServer(checker, metrics))
	lis, err := net.Listen("tcp", cfg.ListenAddr)
	if err != nil {
		logger.Error("listening for ext_proc failed", "addr", cfg.ListenAddr, "error", err)
		os.Exit(1)
	}

	health := &http.Server{Addr: cfg.HealthAddr, Handler: healthMux(metrics.Status), ReadHeaderTimeout: 5 * time.Second}
	go func() {
		if err := health.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
			logger.Error("health server stopped", "error", err)
			cancel()
		}
	}()

	// Serve returns as soon as a stop begins, so main waits for stopped
	// before it flushes telemetry and exits, letting open streams finish.
	stopped := make(chan struct{})
	go func() {
		defer close(stopped)
		<-ctx.Done()
		stopGRPC(grpcSrv, shutdownTimeout)
		sctx, scancel := context.WithTimeout(context.Background(), shutdownTimeout)
		defer scancel()
		_ = health.Shutdown(sctx)
	}()

	logger.Info("limit checker serving",
		"addr", cfg.ListenAddr, "health_addr", cfg.HealthAddr,
		"limits", cfg.LimitsNamespace+"/"+cfg.LimitsConfigMap,
		"spend_refresh", cfg.SpendRefresh.String(), "owner_ttl", cfg.OwnerTTL.String(), "owner_negative_ttl", cfg.OwnerNegTTL.String(),
		"message_timeout", cfg.MessageTimeout.String(), "owner_lookup_timeout", lookupTimeout(cfg.MessageTimeout).String())
	if err := grpcSrv.Serve(lis); err != nil {
		logger.Error("ext_proc server stopped", "error", err)
	}
	cancel()
	<-stopped
}

// newKubeClient is a client that can list and watch the limits ConfigMap.
func newKubeClient() (client.WithWatch, error) {
	restCfg, err := kubeconfig.GetConfig()
	if err != nil {
		return nil, fmt.Errorf("loading the Kubernetes config: %w", err)
	}
	scheme := runtime.NewScheme()
	if err := clientgoscheme.AddToScheme(scheme); err != nil {
		return nil, fmt.Errorf("building the scheme: %w", err)
	}
	return client.NewWithWatch(restCfg, client.Options{Scheme: scheme})
}

// healthMux answers /healthz and /readyz, and the checker's counts at
// /status (checkerstatus.Path) for the key manager's Checker health page.
// The checker is ready as soon as it serves: before its sources have
// loaded, every check fails open.
func healthMux(status func() checkerstatus.Status) *http.ServeMux {
	mux := http.NewServeMux()
	ok := func(w http.ResponseWriter, _ *http.Request) { _, _ = w.Write([]byte("ok\n")) }
	mux.HandleFunc("GET /healthz", ok)
	mux.HandleFunc("GET /readyz", ok)
	mux.HandleFunc("GET "+checkerstatus.Path, func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(status())
	})
	return mux
}

// stopGRPC lets open streams finish for up to timeout, then closes them.
func stopGRPC(s *grpc.Server, timeout time.Duration) {
	done := make(chan struct{})
	go func() { s.GracefulStop(); close(done) }()
	select {
	case <-done:
	case <-time.After(timeout):
		s.Stop()
	}
}
