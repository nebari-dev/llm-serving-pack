package extproc

import (
	"context"
	"os"
	"sync"
	"time"

	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/metric"
	metricnoop "go.opentelemetry.io/otel/metric/noop"
	"go.opentelemetry.io/otel/trace"
	tracenoop "go.opentelemetry.io/otel/trace/noop"

	"github.com/nebari-dev/llm-serving-pack/shared/checkerstatus"
)

// instrumentationName names the meter and tracer the checker's telemetry
// comes from.
const instrumentationName = "github.com/nebari-dev/llm-serving-pack/limit-checker/internal/extproc"

// Telemetry names (contract P16).
const (
	MetricChecks    = "llm.limit.checks"
	MetricRefusals  = "llm.limit.refusals"
	MetricFailOpen  = "llm.limit.fail_open"
	MetricSpendAge  = "llm.limit.spend_age"
	SpanCheck       = "llm.limit.check"
	AttrReason      = "reason"
	AttrSpanRefused = "llm.limit.refused"
	AttrSpanReason  = "llm.limit.fail_open.reason"
	AttrSpanCaller  = "llm.limit.caller"
)

// SpendAge reports the time since the last successful spend refresh; ok is
// false before any refresh has succeeded. spendcache.Cache.Age is one.
type SpendAge func() (age time.Duration, ok bool)

// Metrics holds the checker's instruments and its tracer: the counters
// llm.limit.checks, llm.limit.refusals and llm.limit.fail_open (attribute
// reason), the gauge llm.limit.spend_age in seconds, and one span per check.
// It also keeps the same counts in the process, for Status.
type Metrics struct {
	checks   metric.Int64Counter
	refusals metric.Int64Counter
	failOpen metric.Int64Counter
	tracer   trace.Tracer

	age     SpendAge
	started time.Time
	pod     string
	mu      sync.Mutex
	counts  checkerstatus.Status
}

// NewMetrics creates the instruments on mp and the tracer on tp. A nil
// provider is OTel's no-op one. age feeds the spend_age gauge; with nil age,
// or before the first refresh, the gauge reports nothing.
func NewMetrics(mp metric.MeterProvider, tp trace.TracerProvider, age SpendAge) (*Metrics, error) {
	if mp == nil {
		mp = metricnoop.NewMeterProvider()
	}
	if tp == nil {
		tp = tracenoop.NewTracerProvider()
	}
	meter := mp.Meter(instrumentationName)
	pod, _ := os.Hostname()
	m := &Metrics{tracer: tp.Tracer(instrumentationName), age: age, started: time.Now().UTC(), pod: pod}
	var err error
	if m.checks, err = meter.Int64Counter(MetricChecks,
		metric.WithDescription("Model calls the limit checker decided."),
		metric.WithUnit("{call}")); err != nil {
		return nil, err
	}
	if m.refusals, err = meter.Int64Counter(MetricRefusals,
		metric.WithDescription("Model calls refused for being over the spend limit."),
		metric.WithUnit("{call}")); err != nil {
		return nil, err
	}
	if m.failOpen, err = meter.Int64Counter(MetricFailOpen,
		metric.WithDescription("Model calls let through unchecked, by reason."),
		metric.WithUnit("{call}")); err != nil {
		return nil, err
	}
	if _, err = meter.Float64ObservableGauge(MetricSpendAge,
		metric.WithDescription("Seconds since the last successful spend refresh."),
		metric.WithUnit("s"),
		metric.WithFloat64Callback(func(_ context.Context, o metric.Float64Observer) error {
			if age == nil {
				return nil
			}
			if a, ok := age(); ok {
				o.Observe(a.Seconds())
			}
			return nil
		})); err != nil {
		return nil, err
	}
	return m, nil
}

// record counts one decided check.
func (m *Metrics) record(ctx context.Context, refused bool, failOpenReason string) {
	m.mu.Lock()
	m.counts.Checks++
	if refused {
		m.counts.Refusals++
	}
	if failOpenReason != "" {
		if m.counts.FailOpen == nil {
			m.counts.FailOpen = map[string]int64{}
		}
		m.counts.FailOpen[failOpenReason]++
	}
	m.mu.Unlock()

	m.checks.Add(ctx, 1)
	if refused {
		m.refusals.Add(ctx, 1)
	}
	if failOpenReason != "" {
		m.failOpen.Add(ctx, 1, metric.WithAttributes(attribute.String(AttrReason, failOpenReason)))
	}
}

// Status is the counts since the process started, and the spend's age.
func (m *Metrics) Status() checkerstatus.Status {
	m.mu.Lock()
	st := m.counts
	st.FailOpen = make(map[string]int64, len(m.counts.FailOpen))
	for k, v := range m.counts.FailOpen {
		st.FailOpen[k] = v
	}
	m.mu.Unlock()
	st.Pod, st.StartedAt = m.pod, m.started
	if m.age != nil {
		if a, ok := m.age(); ok {
			secs := a.Seconds()
			st.SpendAgeSeconds = &secs
		}
	}
	return st
}
