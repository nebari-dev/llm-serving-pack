package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.40.0"
)

// serviceName is the default service.name; OTEL_SERVICE_NAME overrides it.
const serviceName = "nebari-llm-key-manager"

// setupTelemetry installs a global tracer provider that exports spans over
// OTLP, configured only by the standard OTEL_* variables. It exports nothing,
// and leaves OTel's no-op provider in place, when OTEL_SDK_DISABLED is true
// (the Go SDK does not read it itself), when OTEL_TRACES_EXPORTER is none, or
// when neither OTEL_EXPORTER_OTLP_ENDPOINT nor
// OTEL_EXPORTER_OTLP_TRACES_ENDPOINT is set. OTEL_EXPORTER_OTLP_PROTOCOL (or
// its TRACES_ variant) picks grpc or http/protobuf, the default.
//
// It never fails and never waits on the network: the exporters do no I/O
// until the first batch, which runs in the background, and a setup error is
// logged and leaves telemetry off. The returned shutdown flushes what is
// pending within the context it is given; call it with a bounded one.
func setupTelemetry(ctx context.Context, logger *slog.Logger) (shutdown func(context.Context)) {
	noop := func(context.Context) {}
	if strings.EqualFold(strings.TrimSpace(os.Getenv("OTEL_SDK_DISABLED")), "true") {
		logger.Info("telemetry off: OTEL_SDK_DISABLED is true")
		return noop
	}
	if strings.EqualFold(strings.TrimSpace(os.Getenv("OTEL_TRACES_EXPORTER")), "none") {
		logger.Info("telemetry off: OTEL_TRACES_EXPORTER is none")
		return noop
	}
	if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") == "" && os.Getenv("OTEL_EXPORTER_OTLP_TRACES_ENDPOINT") == "" {
		logger.Info("telemetry off: no OTLP endpoint set")
		return noop
	}

	protocol := os.Getenv("OTEL_EXPORTER_OTLP_TRACES_PROTOCOL")
	if protocol == "" {
		protocol = os.Getenv("OTEL_EXPORTER_OTLP_PROTOCOL")
	}
	exp, err := newTraceExporter(ctx, strings.TrimSpace(protocol))
	if err != nil {
		logger.Error("telemetry off: creating the OTLP exporter failed", "error", err)
		return noop
	}
	res, err := resource.New(ctx,
		resource.WithAttributes(semconv.ServiceName(serviceName)),
		resource.WithFromEnv(), // OTEL_SERVICE_NAME, OTEL_RESOURCE_ATTRIBUTES
		resource.WithTelemetrySDK(),
	)
	if err != nil {
		// A partial resource is still usable; say what was dropped.
		logger.Warn("telemetry resource incomplete", "error", err)
	}
	tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(exp), sdktrace.WithResource(res))
	otel.SetTracerProvider(tp)
	otel.SetTextMapPropagator(propagation.NewCompositeTextMapPropagator(propagation.TraceContext{}, propagation.Baggage{}))
	logger.Info("telemetry on: exporting spans over OTLP", "protocol", protocolName(protocol))

	return func(ctx context.Context) {
		if err := tp.Shutdown(ctx); err != nil {
			logger.Warn("telemetry shutdown did not finish", "error", err)
		}
	}
}

func newTraceExporter(ctx context.Context, protocol string) (*otlptrace.Exporter, error) {
	switch protocol {
	case "grpc":
		return otlptracegrpc.New(ctx)
	case "", "http/protobuf":
		return otlptracehttp.New(ctx)
	default:
		return nil, fmt.Errorf("OTLP protocol %q: want grpc or http/protobuf", protocol)
	}
}

func protocolName(p string) string {
	if p == "" {
		return "http/protobuf"
	}
	return p
}
