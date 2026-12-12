package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetricgrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlpmetric/otlpmetrichttp"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracegrpc"
	"go.opentelemetry.io/otel/exporters/otlp/otlptrace/otlptracehttp"
	"go.opentelemetry.io/otel/metric"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/resource"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	semconv "go.opentelemetry.io/otel/semconv/v1.40.0"
	"go.opentelemetry.io/otel/trace"
)

// serviceName is the default service.name; OTEL_SERVICE_NAME overrides it.
const serviceName = "nebari-llm-limit-checker"

// telemetry is what setupTelemetry built. A nil provider means that signal
// is off; extproc.NewMetrics then uses OTel's no-op provider.
type telemetry struct {
	meters  metric.MeterProvider
	tracers trace.TracerProvider
	stop    []func(context.Context) error
}

// shutdown flushes and stops the providers within ctx; call it with a
// bounded context, since an unreachable collector can otherwise hold it for
// the exporters' own timeouts.
func (t *telemetry) shutdown(ctx context.Context) error {
	var errs []error
	for _, stop := range t.stop {
		errs = append(errs, stop(ctx))
	}
	return errors.Join(errs...)
}

// setupTelemetry builds a tracer provider and a meter provider that export
// over OTLP, configured only by the standard OTEL_* variables. Both are off
// when OTEL_SDK_DISABLED is true (the Go SDK does not read it itself, C5).
// Each signal is off when OTEL_<SIGNAL>_EXPORTER is none, or when neither
// OTEL_EXPORTER_OTLP_ENDPOINT nor OTEL_EXPORTER_OTLP_<SIGNAL>_ENDPOINT is
// set. OTEL_EXPORTER_OTLP_PROTOCOL (or its per-signal variant) picks grpc or
// http/protobuf, the default.
//
// It never fails and never waits on the network: the exporters do no I/O
// until their first export, which runs in the background. A setup error is
// logged and leaves that signal off.
func setupTelemetry(ctx context.Context, logger *slog.Logger) *telemetry {
	t := &telemetry{}
	if envTrue("OTEL_SDK_DISABLED") {
		logger.Info("telemetry off: OTEL_SDK_DISABLED is true")
		return t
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

	if on, why := signalOn("TRACES"); !on {
		logger.Info("traces off: " + why)
	} else if exp, err := newSpanExporter(ctx, protocol("TRACES")); err != nil {
		logger.Error("traces off: creating the OTLP exporter failed", "error", err)
	} else {
		tp := sdktrace.NewTracerProvider(sdktrace.WithBatcher(exp), sdktrace.WithResource(res))
		t.tracers, t.stop = tp, append(t.stop, tp.Shutdown)
		logger.Info("traces on: exporting over OTLP", "protocol", protocolName(protocol("TRACES")))
	}

	if on, why := signalOn("METRICS"); !on {
		logger.Info("metrics off: " + why)
	} else if exp, err := newMetricExporter(ctx, protocol("METRICS")); err != nil {
		logger.Error("metrics off: creating the OTLP exporter failed", "error", err)
	} else {
		mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(sdkmetric.NewPeriodicReader(exp)), sdkmetric.WithResource(res))
		t.meters, t.stop = mp, append(t.stop, mp.Shutdown)
		logger.Info("metrics on: exporting over OTLP", "protocol", protocolName(protocol("METRICS")))
	}
	return t
}

// signalOn says whether a signal (TRACES or METRICS) exports, and why not.
func signalOn(signal string) (bool, string) {
	if strings.EqualFold(strings.TrimSpace(os.Getenv("OTEL_"+signal+"_EXPORTER")), "none") {
		return false, "OTEL_" + signal + "_EXPORTER is none"
	}
	if os.Getenv("OTEL_EXPORTER_OTLP_ENDPOINT") == "" && os.Getenv("OTEL_EXPORTER_OTLP_"+signal+"_ENDPOINT") == "" {
		return false, "no OTLP endpoint set"
	}
	return true, ""
}

func protocol(signal string) string {
	if p := strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_" + signal + "_PROTOCOL")); p != "" {
		return p
	}
	return strings.TrimSpace(os.Getenv("OTEL_EXPORTER_OTLP_PROTOCOL"))
}

func newSpanExporter(ctx context.Context, protocol string) (sdktrace.SpanExporter, error) {
	switch protocol {
	case "grpc":
		return otlptracegrpc.New(ctx)
	case "", "http/protobuf":
		return otlptracehttp.New(ctx)
	default:
		return nil, fmt.Errorf("OTLP protocol %q: want grpc or http/protobuf", protocol)
	}
}

func newMetricExporter(ctx context.Context, protocol string) (sdkmetric.Exporter, error) {
	switch protocol {
	case "grpc":
		return otlpmetricgrpc.New(ctx)
	case "", "http/protobuf":
		return otlpmetrichttp.New(ctx)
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

func envTrue(key string) bool {
	return strings.EqualFold(strings.TrimSpace(os.Getenv(key)), "true")
}
