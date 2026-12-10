package spendcache

import (
	"context"
	"errors"
	"log/slog"
	"strings"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nebari-dev/llm-serving-pack/shared/limits"
	"github.com/nebari-dev/llm-serving-pack/shared/spend"
)

// fakeCosts is a spend.Costs with one priced feature "tokens" whose cost per
// subject is by. When err is set every call fails.
type fakeCosts struct {
	mu           sync.Mutex
	by           map[string]limits.Amount
	err          error
	featureCalls int
	from, to     time.Time
	ctxs         []context.Context
	// cancel, when set, is called by Features, which then fails with the
	// context's error: a shutdown that lands during a refresh.
	cancel context.CancelFunc
}

func (f *fakeCosts) Features(ctx context.Context) ([]spend.Feature, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.featureCalls++
	f.ctxs = append(f.ctxs, ctx)
	if f.cancel != nil {
		f.cancel()
		return nil, ctx.Err()
	}
	if f.err != nil {
		return nil, f.err
	}
	return []spend.Feature{{ID: "tokens", Priced: true}, {ID: "requests"}}, nil
}

func (f *fakeCosts) BySubject(ctx context.Context, featureID string, from, to time.Time) (map[string]limits.Amount, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ctxs = append(f.ctxs, ctx)
	f.from, f.to = from, to
	if f.err != nil {
		return nil, f.err
	}
	out := map[string]limits.Amount{}
	for k, v := range f.by {
		out[k] = v
	}
	return out, nil
}

func (f *fakeCosts) set(by map[string]limits.Amount, err error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.by, f.err = by, err
}

func (f *fakeCosts) calls() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.featureCalls
}

func amt(t *testing.T, s string) limits.Amount {
	t.Helper()
	a, err := limits.ParseAmount(s)
	if err != nil {
		t.Fatalf("ParseAmount(%q): %v", s, err)
	}
	return a
}

func at(s string) time.Time {
	tm, err := time.Parse(time.RFC3339, s)
	if err != nil {
		panic(err)
	}
	return tm
}

// step is one action against the cache at a fake time: a refresh (with the
// totals OpenMeter answers, or a failure) or a Spent check.
type step struct {
	at      string
	refresh bool
	by      map[string]string
	fail    bool

	subject    string
	wantAmount string
	wantAge    time.Duration
	wantLoaded bool
}

func TestCacheSpent(t *testing.T) {
	tests := []struct {
		name  string
		steps []step
	}{
		{
			name: "before the first refresh nothing is loaded",
			steps: []step{
				{at: "2026-12-10T12:00:00Z", subject: "alice", wantAmount: "0", wantAge: 0, wantLoaded: false},
			},
		},
		{
			name: "a failed first refresh leaves nothing loaded",
			steps: []step{
				{at: "2026-12-10T12:00:00Z", refresh: true, fail: true},
				{at: "2026-12-10T12:01:00Z", subject: "alice", wantAmount: "0", wantAge: 0, wantLoaded: false},
			},
		},
		{
			name: "a loaded subject has its total and an absent subject has spent nothing",
			steps: []step{
				{at: "2026-12-10T12:00:00Z", refresh: true, by: map[string]string{"alice": "3.25", "": "99"}},
				{at: "2026-12-10T12:00:30Z", subject: "alice", wantAmount: "3.25", wantAge: 30 * time.Second, wantLoaded: true},
				{at: "2026-12-10T12:00:30Z", subject: "bob", wantAmount: "0", wantAge: 30 * time.Second, wantLoaded: true},
				{at: "2026-12-10T12:00:30Z", subject: "", wantAmount: "0", wantAge: 30 * time.Second, wantLoaded: true},
			},
		},
		{
			name: "a failed refresh keeps the totals at any age within the month and age grows",
			steps: []step{
				{at: "2026-12-01T00:00:00Z", refresh: true, by: map[string]string{"alice": "10"}},
				{at: "2026-12-01T00:01:00Z", refresh: true, fail: true},
				{at: "2026-12-01T00:01:00Z", subject: "alice", wantAmount: "10", wantAge: time.Minute, wantLoaded: true},
				{at: "2026-12-20T00:00:00Z", refresh: true, fail: true},
				{at: "2026-12-31T23:59:59Z", subject: "alice", wantAmount: "10", wantAge: 31*24*time.Hour - time.Second, wantLoaded: true},
			},
		},
		{
			name: "age resets on a successful refresh",
			steps: []step{
				{at: "2026-12-10T12:00:00Z", refresh: true, by: map[string]string{"alice": "1"}},
				{at: "2026-12-10T12:05:00Z", refresh: true, fail: true},
				{at: "2026-12-10T12:10:00Z", subject: "alice", wantAmount: "1", wantAge: 10 * time.Minute, wantLoaded: true},
				{at: "2026-12-10T12:10:00Z", refresh: true, by: map[string]string{"alice": "2"}},
				{at: "2026-12-10T12:10:05Z", subject: "alice", wantAmount: "2", wantAge: 5 * time.Second, wantLoaded: true},
			},
		},
		{
			name: "a clock stepped back before the last refresh gives age 0",
			steps: []step{
				{at: "2026-12-10T12:00:00Z", refresh: true, by: map[string]string{"alice": "4"}},
				{at: "2026-12-10T11:59:00Z", subject: "alice", wantAmount: "4", wantAge: 0, wantLoaded: true},
			},
		},
		{
			name: "the month boundary drops the totals until a refresh for the new month succeeds",
			steps: []step{
				{at: "2026-12-31T23:00:00Z", refresh: true, by: map[string]string{"alice": "10"}},
				{at: "2026-12-31T23:59:59Z", subject: "alice", wantAmount: "10", wantAge: time.Hour - time.Second, wantLoaded: true},
				{at: "2027-01-01T00:00:00Z", subject: "alice", wantAmount: "0", wantAge: time.Hour, wantLoaded: false},
				{at: "2027-01-01T00:05:00Z", refresh: true, fail: true},
				{at: "2027-01-01T00:06:00Z", subject: "alice", wantAmount: "0", wantAge: time.Hour + 6*time.Minute, wantLoaded: false},
				{at: "2027-01-01T00:10:00Z", refresh: true, by: map[string]string{"alice": "0.5"}},
				{at: "2027-01-01T00:10:01Z", subject: "alice", wantAmount: "0.5", wantAge: time.Second, wantLoaded: true},
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			costs := &fakeCosts{}
			var now time.Time
			c := &Cache{Costs: costs, Every: time.Minute, Now: func() time.Time { return now }}
			for i, s := range tt.steps {
				now = at(s.at)
				if s.refresh {
					by := map[string]limits.Amount{}
					for k, v := range s.by {
						by[k] = amt(t, v)
					}
					var err error
					if s.fail {
						err = errors.New("openmeter answered 503 Service Unavailable")
					}
					costs.set(by, err)
					gotErr := c.refresh(context.Background())
					if (gotErr != nil) != s.fail {
						t.Fatalf("step %d: refresh error = %v, want failure %v", i, gotErr, s.fail)
					}
					continue
				}
				amount, age, loaded := c.Spent(s.subject)
				if amount.Cmp(amt(t, s.wantAmount)) != 0 || age != s.wantAge || loaded != s.wantLoaded {
					t.Errorf("step %d: Spent(%q) = (%s, %v, %v), want (%s, %v, %v)",
						i, s.subject, amount, age, loaded, s.wantAmount, s.wantAge, s.wantLoaded)
				}
				gotAge, ever := c.Age()
				if gotAge != s.wantAge || ever != (s.wantAge != 0 || s.wantLoaded) {
					t.Errorf("step %d: Age() = (%v, %v), want (%v, %v)", i, gotAge, ever, s.wantAge, s.wantAge != 0 || s.wantLoaded)
				}
			}
		})
	}
}

func TestCacheRefreshAsksForTheCurrentMonth(t *testing.T) {
	tests := []struct {
		name     string
		now      string
		from, to string
	}{
		{name: "mid month", now: "2026-12-10T12:00:00Z", from: "2026-12-01T00:00:00Z", to: "2027-01-01T00:00:00Z"},
		{name: "first instant of a month", now: "2027-01-01T00:00:00Z", from: "2027-01-01T00:00:00Z", to: "2027-02-01T00:00:00Z"},
		{name: "a non-UTC clock is read in UTC", now: "2027-01-31T20:00:00-05:00", from: "2027-02-01T00:00:00Z", to: "2027-03-01T00:00:00Z"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			costs := &fakeCosts{}
			c := &Cache{Costs: costs, Every: time.Minute, Now: func() time.Time { return at(tt.now) }}
			if err := c.refresh(context.Background()); err != nil {
				t.Fatalf("refresh: %v", err)
			}
			if !costs.from.Equal(at(tt.from)) || !costs.to.Equal(at(tt.to)) {
				t.Errorf("asked [%s, %s), want [%s, %s)", costs.from, costs.to, tt.from, tt.to)
			}
		})
	}
}

type ctxKey struct{}

func TestCacheRun(t *testing.T) {
	const every = time.Minute
	tests := []struct {
		name      string
		elapsed   time.Duration
		wantCalls int
	}{
		{name: "refreshes once at start", elapsed: 0, wantCalls: 1},
		{name: "refreshes again after one interval", elapsed: every, wantCalls: 2},
		{name: "refreshes once per interval", elapsed: 3 * every, wantCalls: 4},
		{name: "not before the interval ends", elapsed: every - time.Second, wantCalls: 1},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				costs := &fakeCosts{by: map[string]limits.Amount{"alice": amt(t, "1")}}
				c := &Cache{Costs: costs, Every: every, Now: time.Now}
				ctx, cancel := context.WithCancel(context.WithValue(context.Background(), ctxKey{}, "run"))
				done := make(chan struct{})
				go func() {
					c.Run(ctx)
					close(done)
				}()
				time.Sleep(tt.elapsed)
				synctest.Wait()
				if got := costs.calls(); got != tt.wantCalls {
					t.Errorf("refreshes after %v = %d, want %d", tt.elapsed, got, tt.wantCalls)
				}
				if _, _, loaded := c.Spent("alice"); !loaded {
					t.Error("Spent after a successful refresh: loaded = false")
				}
				costs.mu.Lock()
				for i, cctx := range costs.ctxs {
					if cctx.Value(ctxKey{}) != "run" {
						t.Errorf("call %d did not run on Run's context", i)
					}
				}
				costs.mu.Unlock()

				cancel()
				synctest.Wait()
				select {
				case <-done:
				default:
					t.Fatal("Run did not return after its context ended")
				}
			})
		})
	}
}

// recorder is a slog.Handler that keeps every record.
type recorder struct {
	mu      sync.Mutex
	records []slog.Record
}

func (r *recorder) Enabled(context.Context, slog.Level) bool { return true }
func (r *recorder) Handle(_ context.Context, rec slog.Record) error {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.records = append(r.records, rec.Clone())
	return nil
}
func (r *recorder) WithAttrs([]slog.Attr) slog.Handler { return r }
func (r *recorder) WithGroup(string) slog.Handler      { return r }

func TestCacheRunLogsFailedRefresh(t *testing.T) {
	tests := []struct {
		name         string
		err          error
		cancelInside bool
		wantWarns    int
		wantInError  string
	}{
		{name: "a failed refresh logs one warn line naming the error", err: errors.New("spend: list features: openmeter answered 503 Service Unavailable"), wantWarns: 1, wantInError: "503 Service Unavailable"},
		{name: "a successful refresh logs nothing", wantWarns: 0},
		{name: "a refresh cut short by shutdown logs nothing", cancelInside: true, wantWarns: 0},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			rec := &recorder{}
			prev := slog.Default()
			slog.SetDefault(slog.New(rec))
			t.Cleanup(func() { slog.SetDefault(prev) })

			synctest.Test(t, func(t *testing.T) {
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				costs := &fakeCosts{by: map[string]limits.Amount{}, err: tt.err}
				if tt.cancelInside {
					costs.cancel = cancel
				}
				c := &Cache{Costs: costs, Every: time.Minute, Now: time.Now}
				done := make(chan struct{})
				go func() {
					c.Run(ctx)
					close(done)
				}()
				synctest.Wait() // the first refresh has run
				cancel()
				<-done
			})

			rec.mu.Lock()
			defer rec.mu.Unlock()
			var warns []slog.Record
			for _, r := range rec.records {
				if r.Level == slog.LevelWarn {
					warns = append(warns, r)
				}
			}
			if len(warns) != tt.wantWarns || len(rec.records) != tt.wantWarns {
				t.Fatalf("logged %d records, %d at warn; want %d warn and nothing else", len(rec.records), len(warns), tt.wantWarns)
			}
			if tt.wantWarns == 0 {
				return
			}
			var gotErr string
			warns[0].Attrs(func(a slog.Attr) bool {
				if a.Key == "error" {
					gotErr = a.Value.String()
				}
				return true
			})
			if !strings.Contains(gotErr, tt.wantInError) {
				t.Errorf("warn error attribute = %q, want it to name %q", gotErr, tt.wantInError)
			}
		})
	}
}
