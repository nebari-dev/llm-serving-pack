package main

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"go.opentelemetry.io/otel"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"

	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/api"
	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/limits"
	sharedlimits "github.com/nebari-dev/llm-serving-pack/shared/limits"
	"github.com/nebari-dev/llm-serving-pack/shared/oidc"
	"github.com/nebari-dev/llm-serving-pack/shared/spend"
)

type emptyStore struct{}

func (emptyStore) Load(context.Context) (sharedlimits.Set, error)          { return sharedlimits.Set{}, nil }
func (emptyStore) Put(context.Context, sharedlimits.Entry) error           { return nil }
func (emptyStore) Delete(context.Context, sharedlimits.Kind, string) error { return nil }
func (emptyStore) DeleteGroup(context.Context, string, oidc.GroupForm) error {
	return nil
}

type noCosts struct{}

func (noCosts) Features(context.Context) ([]spend.Feature, error) { return nil, nil }
func (noCosts) BySubject(context.Context, string, time.Time, time.Time) (map[string]sharedlimits.Amount, error) {
	return nil, nil
}

// TestTelemetryNeverBlocks: whatever the OTEL_* settings, setup returns at
// once, GET /api/limits/me answers, and shutdown ends within its bounded
// context, with no collector anywhere.
func TestTelemetryNeverBlocks(t *testing.T) {
	tests := []struct {
		name      string
		env       map[string]string
		exporting bool
	}{
		{name: "no endpoint", env: map[string]string{}},
		{name: "unreachable endpoint, grpc", env: map[string]string{
			"OTEL_EXPORTER_OTLP_ENDPOINT": "http://10.255.255.1:4317", "OTEL_EXPORTER_OTLP_PROTOCOL": "grpc"}, exporting: true},
		{name: "unreachable endpoint, http/protobuf", env: map[string]string{
			"OTEL_EXPORTER_OTLP_ENDPOINT": "http://10.255.255.1:4318"}, exporting: true},
		{name: "refused traces endpoint", env: map[string]string{
			"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT": "http://127.0.0.1:1/v1/traces"}, exporting: true},
		{name: "SDK disabled with an endpoint", env: map[string]string{
			"OTEL_SDK_DISABLED": "true", "OTEL_EXPORTER_OTLP_ENDPOINT": "http://10.255.255.1:4318"}},
		{name: "SDK disabled, any case", env: map[string]string{
			"OTEL_SDK_DISABLED": "TRUE", "OTEL_EXPORTER_OTLP_ENDPOINT": "http://10.255.255.1:4318"}},
		{name: "traces exporter none", env: map[string]string{
			"OTEL_TRACES_EXPORTER": "none", "OTEL_EXPORTER_OTLP_ENDPOINT": "http://10.255.255.1:4318"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			for _, k := range []string{"OTEL_SDK_DISABLED", "OTEL_TRACES_EXPORTER", "OTEL_EXPORTER_OTLP_ENDPOINT",
				"OTEL_EXPORTER_OTLP_TRACES_ENDPOINT", "OTEL_EXPORTER_OTLP_PROTOCOL", "OTEL_EXPORTER_OTLP_TRACES_PROTOCOL"} {
				t.Setenv(k, tc.env[k])
			}
			prev := otel.GetTracerProvider()
			t.Cleanup(func() { otel.SetTracerProvider(prev) })

			start := time.Now()
			shutdown := setupTelemetry(context.Background(), discardLogger())
			if d := time.Since(start); d > time.Second {
				t.Errorf("setup took %s", d)
			}
			_, sdk := otel.GetTracerProvider().(*sdktrace.TracerProvider)
			if sdk != tc.exporting {
				t.Errorf("SDK tracer provider installed: %v, want %v", sdk, tc.exporting)
			}

			h := limits.NewHandler(emptyStore{}, noCosts{}, nil, nil, oidc.GroupFormPath, time.Now)
			mux := http.NewServeMux()
			h.RegisterRoutes(mux)
			srv := api.AuthMiddleware(api.AuthConfig{DevMode: true, DevIdentity: api.UserInfo{Subject: "s"}})(mux)
			for range 3 {
				rec := httptest.NewRecorder()
				reqStart := time.Now()
				srv.ServeHTTP(rec, httptest.NewRequest("GET", "/api/limits/me", nil))
				if rec.Code != http.StatusOK {
					t.Fatalf("GET /api/limits/me: %d %s", rec.Code, rec.Body)
				}
				if d := time.Since(reqStart); d > time.Second {
					t.Errorf("request took %s", d)
				}
			}

			ctx, cancel := context.WithTimeout(context.Background(), 500*time.Millisecond)
			defer cancel()
			start = time.Now()
			shutdown(ctx)
			if d := time.Since(start); d > 2*time.Second {
				t.Errorf("shutdown took %s with a 500ms bound", d)
			}
		})
	}
}

func discardLogger() *slog.Logger { return slog.New(slog.NewTextHandler(io.Discard, nil)) }
