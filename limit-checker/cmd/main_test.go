package main

import (
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"net"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/nebari-dev/llm-serving-pack/limit-checker/internal/check"
	"github.com/nebari-dev/llm-serving-pack/limit-checker/internal/extproc"
	"github.com/nebari-dev/llm-serving-pack/shared/checkerstatus"
	"github.com/nebari-dev/llm-serving-pack/shared/limits"
	"github.com/nebari-dev/llm-serving-pack/shared/oidc"
)

func envFrom(m map[string]string) func(string) string {
	return func(k string) string { return m[k] }
}

func required() map[string]string {
	return map[string]string{
		"LLM_LIMITS_NAMESPACE": "llm",
		"LLM_LIMITS_CONFIGMAP": "pack-limits",
		"LLM_KEY_OWNERS_URL":   "http://key-manager:8081",
		"LLM_OPENMETER_URL":    "http://openmeter:8888",
		"LLM_OPENMETER_TOKEN":  "tok-secret-value",
	}
}

func with(m map[string]string, kv ...string) map[string]string {
	out := map[string]string{}
	for k, v := range m {
		out[k] = v
	}
	for i := 0; i+1 < len(kv); i += 2 {
		out[kv[i]] = kv[i+1]
	}
	return out
}

func TestLoadConfig(t *testing.T) {
	tests := []struct {
		name    string
		env     map[string]string
		wantErr []string // substrings of the error; nil for none
		check   func(t *testing.T, c config)
	}{
		{
			name: "defaults",
			env:  required(),
			check: func(t *testing.T, c config) {
				if c.ListenAddr != ":9002" || c.HealthAddr != ":8081" || c.LogLevel != slog.LevelInfo ||
					c.MessageTimeout != 200*time.Millisecond || c.SpendRefresh != 30*time.Second ||
					c.OwnerTTL != 5*time.Minute || c.OwnerNegTTL != 10*time.Second || c.GroupForm != oidc.GroupFormPath {
					t.Errorf("config = %+v", c)
				}
			},
		},
		{
			name: "every setting",
			env: with(required(), "LLM_LISTEN_ADDR", ":7000", "LLM_HEALTH_ADDR", ":7001", "LLM_LOG_LEVEL", "debug",
				"LLM_EXTPROC_MESSAGE_TIMEOUT", "400ms", "LLM_SPEND_REFRESH", "1m", "LLM_OWNER_TTL", "2m", "LLM_OWNER_NEGATIVE_TTL", "30s",
				"LLM_OIDC_GROUPS_CLAIM_FORM", "name"),
			check: func(t *testing.T, c config) {
				if c.ListenAddr != ":7000" || c.HealthAddr != ":7001" || c.LogLevel != slog.LevelDebug ||
					c.MessageTimeout != 400*time.Millisecond || c.SpendRefresh != time.Minute ||
					c.OwnerTTL != 2*time.Minute || c.OwnerNegTTL != 30*time.Second || c.GroupForm != oidc.GroupFormName ||
					c.LimitsNamespace != "llm" || c.LimitsConfigMap != "pack-limits" ||
					c.KeyOwnersURL != "http://key-manager:8081" || c.OpenMeterURL != "http://openmeter:8888" {
					t.Errorf("config = %+v", c)
				}
			},
		},
		{
			name:    "required settings missing",
			env:     map[string]string{},
			wantErr: []string{"LLM_LIMITS_NAMESPACE is required", "LLM_LIMITS_CONFIGMAP is required", "LLM_KEY_OWNERS_URL is required", "LLM_OPENMETER_URL is required"},
		},
		{
			// time.NewTicker panics on a zero interval.
			name:    "zero spend refresh",
			env:     with(required(), "LLM_SPEND_REFRESH", "0s"),
			wantErr: []string{"LLM_SPEND_REFRESH is 0s"},
		},
		{
			name:    "zero owner TTL",
			env:     with(required(), "LLM_OWNER_TTL", "0"),
			wantErr: []string{"LLM_OWNER_TTL is 0s"},
		},
		{
			name:    "zero negative owner TTL",
			env:     with(required(), "LLM_OWNER_NEGATIVE_TTL", "0s"),
			wantErr: []string{"LLM_OWNER_NEGATIVE_TTL is 0s"},
		},
		{
			name:    "negative spend refresh",
			env:     with(required(), "LLM_SPEND_REFRESH", "-5s"),
			wantErr: []string{"LLM_SPEND_REFRESH is -5s"},
		},
		{
			name:    "message timeout too short for a lookup",
			env:     with(required(), "LLM_EXTPROC_MESSAGE_TIMEOUT", "5ms"),
			wantErr: []string{"LLM_EXTPROC_MESSAGE_TIMEOUT is 5ms"},
		},
		{
			name:    "unparseable duration",
			env:     with(required(), "LLM_OWNER_TTL", "soon"),
			wantErr: []string{"LLM_OWNER_TTL"},
		},
		{
			name:    "bad log level",
			env:     with(required(), "LLM_LOG_LEVEL", "chatty"),
			wantErr: []string{"LLM_LOG_LEVEL"},
		},
		{
			name:    "bad group form",
			env:     with(required(), "LLM_OIDC_GROUPS_CLAIM_FORM", "both"),
			wantErr: []string{"LLM_OIDC_GROUPS_CLAIM_FORM"},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			c, err := loadConfig(envFrom(tt.env))
			if tt.wantErr == nil {
				if err != nil {
					t.Fatalf("loadConfig: %v", err)
				}
				tt.check(t, c)
				return
			}
			if err == nil {
				t.Fatal("loadConfig: no error")
			}
			for _, w := range tt.wantErr {
				if !strings.Contains(err.Error(), w) {
					t.Errorf("error %q does not name %q", err, w)
				}
			}
			if strings.Contains(err.Error(), "tok-secret-value") {
				t.Errorf("error carries the OpenMeter token: %q", err)
			}
		})
	}
}

func TestLookupTimeout(t *testing.T) {
	tests := []struct {
		in, want time.Duration
	}{
		{in: 200 * time.Millisecond, want: 150 * time.Millisecond},
		{in: time.Second, want: 750 * time.Millisecond},
		{in: minMessageTimeout, want: 15 * time.Millisecond},
	}
	for _, tt := range tests {
		t.Run(tt.in.String(), func(t *testing.T) {
			got := lookupTimeout(tt.in)
			if got != tt.want || got >= tt.in || got <= 0 {
				t.Errorf("lookupTimeout(%s) = %s, want %s", tt.in, got, tt.want)
			}
		})
	}
}

type staticLimits struct{}

func (staticLimits) Current(context.Context) (limits.Set, error) { return limits.Set{}, nil }

type staticSpend struct{}

func (staticSpend) Spent(string) (limits.Amount, time.Duration, bool) {
	return limits.Amount{}, 0, true
}

type noOwners struct{}

func (noOwners) Owner(context.Context, string) (string, []string, bool, error) {
	return "", nil, false, nil
}

// With no OTLP endpoint, an unreachable one, or the SDK disabled, setup
// returns at once, checks still answer, and shutdown ends within its
// bounded context (C5).
func TestTelemetryNeverBlocks(t *testing.T) {
	// 10.255.255.1 is not routed: a connection there hangs rather than
	// being refused.
	const unreachable = "http://10.255.255.1:4317"
	tests := []struct {
		name        string
		env         map[string]string
		wantTraces  bool
		wantMetrics bool
	}{
		{name: "no endpoint"},
		{name: "unreachable endpoint over grpc", env: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": unreachable, "OTEL_EXPORTER_OTLP_PROTOCOL": "grpc"}, wantTraces: true, wantMetrics: true},
		{name: "unreachable endpoint over http", env: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": unreachable}, wantTraces: true, wantMetrics: true},
		{name: "SDK disabled with an endpoint", env: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": unreachable, "OTEL_SDK_DISABLED": "TRUE"}},
		{name: "metrics exporter none", env: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": unreachable, "OTEL_METRICS_EXPORTER": "none"}, wantTraces: true},
		{name: "traces endpoint only", env: map[string]string{"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": unreachable}, wantTraces: true},
		{name: "unknown protocol leaves the signal off", env: map[string]string{"OTEL_EXPORTER_OTLP_ENDPOINT": unreachable, "OTEL_EXPORTER_OTLP_PROTOCOL": "carrier-pigeon"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			for _, k := range []string{"OTEL_EXPORTER_OTLP_ENDPOINT", "OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "OTEL_EXPORTER_OTLP_METRICS_ENDPOINT",
				"OTEL_EXPORTER_OTLP_PROTOCOL", "OTEL_EXPORTER_OTLP_TRACES_PROTOCOL", "OTEL_EXPORTER_OTLP_METRICS_PROTOCOL",
				"OTEL_SDK_DISABLED", "OTEL_TRACES_EXPORTER", "OTEL_METRICS_EXPORTER"} {
				t.Setenv(k, tt.env[k])
			}
			logger := slog.New(slog.NewTextHandler(io.Discard, nil))

			start := time.Now()
			tel := setupTelemetry(context.Background(), logger)
			if d := time.Since(start); d > time.Second {
				t.Errorf("setup took %s", d)
			}
			if (tel.tracers != nil) != tt.wantTraces || (tel.meters != nil) != tt.wantMetrics {
				t.Errorf("traces on %v, metrics on %v; want %v, %v", tel.tracers != nil, tel.meters != nil, tt.wantTraces, tt.wantMetrics)
			}

			m, err := extproc.NewMetrics(tel.meters, tel.tracers, func() (time.Duration, bool) { return time.Second, true })
			if err != nil {
				t.Fatal(err)
			}
			c := &check.Checker{Limits: staticLimits{}, Spend: staticSpend{}, Owners: noOwners{}, Form: oidc.GroupFormPath}
			if !answers(t, extproc.NewServer(c, m)) {
				t.Error("the check did not answer continue")
			}

			sctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			defer cancel()
			start = time.Now()
			_ = tel.shutdown(sctx) // an unreachable collector may report a flush error
			if d := time.Since(start); d > 2*time.Second {
				t.Errorf("shutdown took %s with a 500ms context", d)
			}
		})
	}
}

// answers sends one token call's request headers to s over an in-process
// gRPC connection and reports whether it was answered "continue".
func answers(t *testing.T, s *extproc.Server) bool {
	t.Helper()
	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer()
	extprocv3.RegisterExternalProcessorServer(srv, s)
	go func() { _ = srv.Serve(lis) }()
	defer srv.Stop()
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = conn.Close() }()

	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
	defer cancel()
	stream, err := extprocv3.NewExternalProcessorClient(conn).Process(ctx)
	if err != nil {
		t.Fatal(err)
	}
	req := &extprocv3.ProcessingRequest{Request: &extprocv3.ProcessingRequest_RequestHeaders{RequestHeaders: &extprocv3.HttpHeaders{
		Headers: &corev3.HeaderMap{Headers: []*corev3.HeaderValue{{Key: "x-auth-subject", RawValue: []byte("alice")}}},
	}}, Attributes: map[string]*structpb.Struct{extproc.AttributesKey: {Fields: map[string]*structpb.Value{
		extproc.AttrRouteName: structpb.NewStringValue("httproute/llm/m-internal/rule/0/match/0/h"),
	}}}}
	if err := stream.Send(req); err != nil {
		t.Fatal(err)
	}
	resp, err := stream.Recv()
	if err != nil {
		t.Fatal(err)
	}
	return resp.GetRequestHeaders() != nil
}

func TestHealth(t *testing.T) {
	tests := []struct {
		path string
		want int
	}{
		{path: "/healthz", want: 200},
		{path: "/readyz", want: 200},
		{path: "/other", want: 404},
	}
	mux := healthMux(func() checkerstatus.Status { return checkerstatus.Status{} })
	for _, tt := range tests {
		t.Run(tt.path, func(t *testing.T) {
			rec := httptest.NewRecorder()
			mux.ServeHTTP(rec, httptest.NewRequest("GET", tt.path, nil))
			if rec.Code != tt.want {
				t.Errorf("GET %s = %d, want %d", tt.path, rec.Code, tt.want)
			}
		})
	}
}

func TestStatusServesTheCounts(t *testing.T) {
	want := checkerstatus.Status{Pod: "checker-0", Checks: 5, Refusals: 2, FailOpen: map[string]int64{"owner_lookup": 1}}
	mux := healthMux(func() checkerstatus.Status { return want })
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", checkerstatus.Path, nil))
	if rec.Code != 200 {
		t.Fatalf("GET %s = %d, want 200", checkerstatus.Path, rec.Code)
	}
	if ct := rec.Header().Get("Content-Type"); ct != "application/json" {
		t.Errorf("Content-Type = %q, want application/json", ct)
	}
	var got checkerstatus.Status
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatalf("decoding %q: %v", rec.Body.String(), err)
	}
	if got.Pod != want.Pod || got.Checks != 5 || got.Refusals != 2 || got.FailOpen["owner_lookup"] != 1 || got.SpendAgeSeconds != nil {
		t.Errorf("status = %+v, want %+v", got, want)
	}
}
