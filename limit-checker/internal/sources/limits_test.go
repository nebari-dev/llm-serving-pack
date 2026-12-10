package sources

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/watch"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/nebari-dev/llm-serving-pack/limit-checker/internal/check"
	"github.com/nebari-dev/llm-serving-pack/shared/limits"
)

// The watched ConfigMap is what main gives the checker as its Limits.
var _ check.Limits = (*Limits)(nil)

const (
	testNS   = "llm"
	testName = "pack-limits"
	setA     = `{"default":{"kind":"default","key":"","limit":"10"}}`
	setB     = `{"default":{"kind":"default","key":"","limit":"20"},"people":{"sub-a":{"kind":"person","key":"sub-a","limit":"0"}}}`
)

func limitsConfigMap(name, data string) *corev1.ConfigMap {
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Namespace: testNS, Name: name},
		Data:       map[string]string{LimitsKey: data},
	}
}

// newFakeClient is a fake API server that, like the real one, can select
// ConfigMaps by metadata.name.
func newFakeClient(objs ...client.Object) client.WithWatch {
	return fake.NewClientBuilder().
		WithIndex(&corev1.ConfigMap{}, "metadata.name", func(o client.Object) []string { return []string{o.GetName()} }).
		WithObjects(objs...).
		Build()
}

func setJSON(t *testing.T, s limits.Set) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func canonical(t *testing.T, raw string) string {
	t.Helper()
	var s limits.Set
	if err := json.Unmarshal([]byte(raw), &s); err != nil {
		t.Fatal(err)
	}
	return setJSON(t, s)
}

// waitFor calls Current until ok accepts its answer, or fails the test.
func waitFor(t *testing.T, l *Limits, what string, ok func(limits.Set, error) bool) {
	t.Helper()
	deadline := time.Now().Add(5 * time.Second)
	for {
		s, err := l.Current(context.Background())
		if ok(s, err) {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("waiting for %s: last answer %s, %v", what, setJSON(t, s), err)
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func TestLimitsCurrent(t *testing.T) {
	tests := []struct {
		name    string
		initial []client.Object
		// change is applied once the first answer is served; nil for none.
		change func(ctx context.Context, c client.Client) error
		// want is the Set served at the end, as JSON.
		want string
		// wantErrOnce: after the change, one Current answers an error and the
		// next serves want.
		wantErrOnce bool
	}{
		{name: "missing object is an empty Set", want: `{}`},
		{name: "missing key is an empty Set", initial: []client.Object{&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Namespace: testNS, Name: testName}}}, want: `{}`},
		{name: "another ConfigMap is ignored", initial: []client.Object{limitsConfigMap("other", setB)}, want: `{}`},
		{name: "stored Set", initial: []client.Object{limitsConfigMap(testName, setA)}, want: setA},
		{name: "an update is seen without a restart", initial: []client.Object{limitsConfigMap(testName, setA)},
			change: func(ctx context.Context, c client.Client) error {
				return c.Update(ctx, limitsConfigMap(testName, setB))
			},
			want: setB},
		{name: "a created object is seen",
			change: func(ctx context.Context, c client.Client) error {
				return c.Create(ctx, limitsConfigMap(testName, setB))
			},
			want: setB},
		{name: "a deleted object is an empty Set", initial: []client.Object{limitsConfigMap(testName, setA)},
			change: func(ctx context.Context, c client.Client) error { return c.Delete(ctx, limitsConfigMap(testName, "")) },
			want:   `{}`},
		{name: "a change to another ConfigMap is ignored", initial: []client.Object{limitsConfigMap(testName, setA)},
			change: func(ctx context.Context, c client.Client) error { return c.Create(ctx, limitsConfigMap("other", setB)) },
			want:   setA},
		{name: "malformed limits.json keeps the last good Set and answers an error once", initial: []client.Object{limitsConfigMap(testName, setA)},
			change: func(ctx context.Context, c client.Client) error {
				return c.Update(ctx, limitsConfigMap(testName, `{"default":{"limit":10}}`))
			},
			want: setA, wantErrOnce: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			c := newFakeClient(tt.initial...)
			l := NewLimits(c, testNS, testName)

			if _, err := l.Current(ctx); err == nil {
				t.Error("Current before the first read answered no error")
			}
			done := make(chan struct{})
			go func() { defer close(done); l.Run(ctx) }()
			defer func() { cancel(); <-done }()

			waitFor(t, l, "the first answer", func(_ limits.Set, err error) bool { return err == nil })
			if tt.change != nil {
				if err := tt.change(ctx, c); err != nil {
					t.Fatal(err)
				}
			}
			want := canonical(t, tt.want)
			if tt.wantErrOnce {
				waitFor(t, l, "the error", func(s limits.Set, err error) bool {
					if err == nil && setJSON(t, s) != want {
						t.Fatalf("before the error: served %s, want %s", setJSON(t, s), want)
					}
					return err != nil
				})
				s, err := l.Current(ctx)
				if err != nil || setJSON(t, s) != want {
					t.Fatalf("after the error: Current = %s, %v; want %s", setJSON(t, s), err, want)
				}
			}
			waitFor(t, l, want, func(s limits.Set, err error) bool { return err == nil && setJSON(t, s) == want })
			if s, err := l.Current(ctx); err != nil || setJSON(t, s) != want {
				t.Errorf("Current = %s, %v; want %s", setJSON(t, s), err, want)
			}
		})
	}
}

// A malformed Set on the first read leaves nothing good to serve: every
// call answers an error until a good one is stored.
func TestLimitsMalformedFirst(t *testing.T) {
	tests := []struct {
		name string
		data string
	}{
		{name: "not JSON", data: `{`},
		{name: "number for an amount", data: `{"default":{"kind":"default","key":"","limit":10}}`},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx, cancel := context.WithCancel(context.Background())
			defer cancel()
			c := newFakeClient(limitsConfigMap(testName, tt.data))
			l := NewLimits(c, testNS, testName)
			done := make(chan struct{})
			go func() { defer close(done); l.Run(ctx) }()
			defer func() { cancel(); <-done }()

			// Long enough for the first read to land.
			time.Sleep(100 * time.Millisecond)
			for i := range 3 {
				if _, err := l.Current(ctx); err == nil {
					t.Fatalf("call %d answered no error", i)
				}
			}
			if err := c.Update(ctx, limitsConfigMap(testName, setA)); err != nil {
				t.Fatal(err)
			}
			want := canonical(t, setA)
			waitFor(t, l, want, func(s limits.Set, err error) bool { return err == nil && setJSON(t, s) == want })
		})
	}
}

// scriptedClient answers List from a script (true: an empty list, false: an
// error) and records when each List came. A Watch after a good List ends at
// once, so that round counts as a success.
type scriptedClient struct {
	client.WithWatch
	script []bool
	calls  []time.Time
}

func (s *scriptedClient) List(_ context.Context, list client.ObjectList, _ ...client.ListOption) error {
	ok := len(s.calls) < len(s.script) && s.script[len(s.calls)]
	s.calls = append(s.calls, time.Now())
	if !ok {
		return errors.New("apiserver unavailable")
	}
	list.(*corev1.ConfigMapList).ResourceVersion = "1"
	return nil
}

func (s *scriptedClient) Watch(context.Context, client.ObjectList, ...client.ListOption) (watch.Interface, error) {
	w := watch.NewFake()
	w.Stop()
	return w, nil
}

// A failing list or watch is retried after 1s, doubling to 30s, and the
// wait goes back to 1s after a round that succeeds. Each failure is logged
// once.
func TestLimitsRunBackoff(t *testing.T) {
	tests := []struct {
		name      string
		script    []bool // List outcomes; past the end, every List fails
		wantGaps  []time.Duration
		wantWarns int
	}{
		{
			name:      "failures double to the cap",
			wantGaps:  secs(1, 2, 4, 8, 16, 30, 30),
			wantWarns: 7,
		},
		{
			name:      "a success resets the wait",
			script:    []bool{false, false, false, true, false, false},
			wantGaps:  secs(1, 2, 4, 1, 1, 2),
			wantWarns: 5,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			prev := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&buf, nil)))
			t.Cleanup(func() { slog.SetDefault(prev) })

			synctest.Test(t, func(t *testing.T) {
				c := &scriptedClient{script: tt.script}
				l := NewLimits(c, testNS, testName)
				ctx, cancel := context.WithCancel(context.Background())
				done := make(chan struct{})
				go func() { defer close(done); l.Run(ctx) }()

				var total time.Duration
				for _, g := range tt.wantGaps {
					total += g
				}
				time.Sleep(total + 500*time.Millisecond)
				synctest.Wait()
				cancel()
				<-done

				var gaps []time.Duration
				for i := 1; i < len(c.calls); i++ {
					gaps = append(gaps, c.calls[i].Sub(c.calls[i-1]))
				}
				if !slices.Equal(gaps, tt.wantGaps) {
					t.Errorf("gaps between lists = %v, want %v", gaps, tt.wantGaps)
				}
				// The last list fails, and its warning is written before
				// the wait that cancel ends.
				if n := strings.Count(buf.String(), "limits watch failed"); n != tt.wantWarns+1 {
					t.Errorf("warnings = %d, want %d:\n%s", n, tt.wantWarns+1, buf.String())
				}
			})
		})
	}
}

func secs(s ...int) []time.Duration {
	out := make([]time.Duration, len(s))
	for i, v := range s {
		out[i] = time.Duration(v) * time.Second
	}
	return out
}
