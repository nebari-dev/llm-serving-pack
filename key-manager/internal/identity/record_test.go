package identity

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"k8s.io/apimachinery/pkg/util/validation/field"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"
)

const (
	recNamespace = "llm"
	recName      = "pack-identities"
)

var t0 = time.Date(2026, 12, 10, 9, 0, 0, 0, time.UTC)

// writeCounter counts the Create and Update calls that reach the fake API
// server, and fails the first conflicts Updates with a resourceVersion
// conflict.
type writeCounter struct {
	creates, updates int
	conflicts        int
}

func (w *writeCounter) funcs() interceptor.Funcs {
	return interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			w.creates++
			return c.Create(ctx, obj, opts...)
		},
		Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			w.updates++
			if w.conflicts > 0 {
				w.conflicts--
				return apierrors.NewConflict(schema.GroupResource{Resource: "configmaps"}, obj.GetName(), errors.New("stale resourceVersion"))
			}
			return c.Update(ctx, obj, opts...)
		},
	}
}

func identitiesCM(t *testing.T, records map[string]Seen) *corev1.ConfigMap {
	t.Helper()
	b, err := json.Marshal(records)
	if err != nil {
		t.Fatal(err)
	}
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: recName, Namespace: recNamespace},
		Data:       map[string]string{IdentitiesKey: string(b)},
	}
}

func newFakeKube(t *testing.T, w *writeCounter, objs ...client.Object) client.Client {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).WithInterceptorFuncs(w.funcs()).Build()
}

// stored reads identities.json straight from the fake API server.
func stored(t *testing.T, c client.Client) map[string]Seen {
	t.Helper()
	var cm corev1.ConfigMap
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: recNamespace, Name: recName}, &cm); err != nil {
		t.Fatalf("reading the identities ConfigMap: %v", err)
	}
	out := map[string]Seen{}
	if err := json.Unmarshal([]byte(cm.Data[IdentitiesKey]), &out); err != nil {
		t.Fatalf("decoding %s: %v", IdentitiesKey, err)
	}
	return out
}

func TestConfigMapRecorderRecord(t *testing.T) {
	alice := Seen{Subject: "sub-alice", Username: "alice", Groups: []string{"/team-a", "/llm"}}
	bob := Seen{Username: "bob", Groups: []string{"/team-b"}, RecordedAt: t0.Add(-time.Hour)}

	tests := []struct {
		name        string
		existing    map[string]Seen // nil: no ConfigMap
		seen        Seen
		now         time.Time
		conflicts   int
		wantCreates int
		wantUpdates int
		want        Seen // the stored record for seen.Subject afterwards
	}{
		{
			name:        "missing ConfigMap: first token creates it",
			seen:        alice,
			now:         t0,
			wantCreates: 1,
			want:        Seen{Username: "alice", Groups: []string{"/team-a", "/llm"}, RecordedAt: t0},
		},
		{
			name:        "empty record: first token for a subject writes",
			existing:    map[string]Seen{"sub-bob": bob},
			seen:        alice,
			now:         t0,
			wantUpdates: 1,
			want:        Seen{Username: "alice", Groups: []string{"/team-a", "/llm"}, RecordedAt: t0},
		},
		{
			name:     "same groups and name within a day writes nothing",
			existing: map[string]Seen{"sub-alice": {Username: "alice", Groups: []string{"/team-a", "/llm"}, RecordedAt: t0.Add(-23 * time.Hour)}},
			seen:     alice,
			now:      t0,
			want:     Seen{Username: "alice", Groups: []string{"/team-a", "/llm"}, RecordedAt: t0.Add(-23 * time.Hour)},
		},
		{
			name:     "same groups in another order writes nothing",
			existing: map[string]Seen{"sub-alice": {Username: "alice", Groups: []string{"/llm", "/team-a"}, RecordedAt: t0.Add(-time.Hour)}},
			seen:     alice,
			now:      t0,
			want:     Seen{Username: "alice", Groups: []string{"/llm", "/team-a"}, RecordedAt: t0.Add(-time.Hour)},
		},
		{
			name:     "exactly a day old writes nothing",
			existing: map[string]Seen{"sub-alice": {Username: "alice", Groups: []string{"/team-a", "/llm"}, RecordedAt: t0.Add(-24 * time.Hour)}},
			seen:     alice,
			now:      t0,
			want:     Seen{Username: "alice", Groups: []string{"/team-a", "/llm"}, RecordedAt: t0.Add(-24 * time.Hour)},
		},
		{
			name:        "same after more than a day rewrites recordedAt",
			existing:    map[string]Seen{"sub-alice": {Username: "alice", Groups: []string{"/team-a", "/llm"}, RecordedAt: t0.Add(-25 * time.Hour)}},
			seen:        alice,
			now:         t0,
			wantUpdates: 1,
			want:        Seen{Username: "alice", Groups: []string{"/team-a", "/llm"}, RecordedAt: t0},
		},
		{
			name:        "changed groups write at once",
			existing:    map[string]Seen{"sub-alice": {Username: "alice", Groups: []string{"/team-a"}, RecordedAt: t0.Add(-time.Minute)}},
			seen:        alice,
			now:         t0,
			wantUpdates: 1,
			want:        Seen{Username: "alice", Groups: []string{"/team-a", "/llm"}, RecordedAt: t0},
		},
		{
			name:        "changed username writes at once",
			existing:    map[string]Seen{"sub-alice": {Username: "alice.old", Groups: []string{"/team-a", "/llm"}, RecordedAt: t0.Add(-time.Minute)}},
			seen:        alice,
			now:         t0,
			wantUpdates: 1,
			want:        Seen{Username: "alice", Groups: []string{"/team-a", "/llm"}, RecordedAt: t0},
		},
		{
			name:        "no groups are stored as an empty list",
			seen:        Seen{Subject: "sub-carol", Username: "carol"},
			now:         t0,
			wantCreates: 1,
			want:        Seen{Username: "carol", Groups: []string{}, RecordedAt: t0},
		},
		{
			name:        "a resourceVersion conflict is retried",
			existing:    map[string]Seen{"sub-bob": bob},
			seen:        alice,
			now:         t0,
			conflicts:   2,
			wantUpdates: 3,
			want:        Seen{Username: "alice", Groups: []string{"/team-a", "/llm"}, RecordedAt: t0},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := &writeCounter{conflicts: tc.conflicts}
			var objs []client.Object
			if tc.existing != nil {
				objs = append(objs, identitiesCM(t, tc.existing))
			}
			kube := newFakeKube(t, w, objs...)
			r := NewConfigMapRecorder(kube, recNamespace, recName, func() time.Time { return tc.now })

			if err := r.Record(context.Background(), tc.seen); err != nil {
				t.Fatalf("Record: %v", err)
			}

			if w.creates != tc.wantCreates || w.updates != tc.wantUpdates {
				t.Errorf("writes: %d creates, %d updates; want %d, %d", w.creates, w.updates, tc.wantCreates, tc.wantUpdates)
			}
			got := stored(t, kube)
			rec, ok := got[tc.seen.Subject]
			if !ok {
				t.Fatalf("no record for %q in %v", tc.seen.Subject, got)
			}
			if rec.Username != tc.want.Username || !slices.Equal(rec.Groups, tc.want.Groups) || !rec.RecordedAt.Equal(tc.want.RecordedAt) {
				t.Errorf("stored record = %+v, want %+v", rec, tc.want)
			}
			if rec.Groups == nil {
				t.Error("groups stored as null, want a list")
			}
			for sub, other := range tc.existing {
				if sub == tc.seen.Subject {
					continue
				}
				if g := got[sub]; g.Username != other.Username || !g.RecordedAt.Equal(other.RecordedAt) {
					t.Errorf("record for %q changed: %+v, want %+v", sub, g, other)
				}
			}
		})
	}
}

// A person's repeated requests write at most once a day: after the first
// write, further tokens with the same groups and name write nothing until a
// day has passed, then one write refreshes recordedAt.
func TestConfigMapRecorderWritesAtMostOnceADay(t *testing.T) {
	w := &writeCounter{}
	kube := newFakeKube(t, w)
	now := t0
	r := NewConfigMapRecorder(kube, recNamespace, recName, func() time.Time { return now })
	alice := Seen{Subject: "sub-alice", Username: "alice", Groups: []string{"/llm"}}

	steps := []struct {
		advance    time.Duration
		wantWrites int
	}{
		{0, 1},
		{time.Minute, 1},
		{12 * time.Hour, 1},
		{12*time.Hour - time.Minute, 1}, // exactly a day after the write
		{time.Second, 2},                // more than a day: rewrite
		{time.Hour, 2},
	}
	for i, s := range steps {
		now = now.Add(s.advance)
		if err := r.Record(context.Background(), alice); err != nil {
			t.Fatalf("step %d: Record: %v", i, err)
		}
		if got := w.creates + w.updates; got != s.wantWrites {
			t.Errorf("step %d: %d writes, want %d", i, got, s.wantWrites)
		}
	}
	if got := stored(t, kube)["sub-alice"].RecordedAt; !got.Equal(t0.Add(24*time.Hour + time.Second)) {
		t.Errorf("recordedAt = %v, want the second write's time", got)
	}
}

func TestConfigMapRecorderRecordErrors(t *testing.T) {
	tests := []struct {
		name  string
		objs  []client.Object
		funcs interceptor.Funcs
		seen  Seen
	}{
		{
			name: "no subject",
			seen: Seen{Username: "alice"},
		},
		{
			name: "unreadable identities.json is not overwritten",
			objs: []client.Object{&corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: recName, Namespace: recNamespace},
				Data:       map[string]string{IdentitiesKey: "{not json"},
			}},
			seen: Seen{Subject: "sub-alice", Username: "alice"},
		},
		{
			name: "the API server refuses the write",
			funcs: interceptor.Funcs{Create: func(context.Context, client.WithWatch, client.Object, ...client.CreateOption) error {
				return apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, recName, errors.New("no"))
			}},
			seen: Seen{Subject: "sub-alice", Username: "alice"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			scheme := runtime.NewScheme()
			if err := corev1.AddToScheme(scheme); err != nil {
				t.Fatal(err)
			}
			kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(tc.objs...).WithInterceptorFuncs(tc.funcs).Build()
			r := NewConfigMapRecorder(kube, recNamespace, recName, func() time.Time { return t0 })
			if err := r.Record(context.Background(), tc.seen); err == nil {
				t.Error("Record: want an error")
			}
		})
	}
}

func TestConfigMapRecorderLookup(t *testing.T) {
	records := map[string]Seen{
		"sub-alice": {Username: "alice", Groups: []string{"/llm"}, RecordedAt: t0},
		// A username that moved to another subject: the newer record wins.
		"sub-old": {Username: "bob", Groups: []string{"/old"}, RecordedAt: t0.Add(-48 * time.Hour)},
		"sub-bob": {Username: "bob", Groups: []string{"/team-b"}, RecordedAt: t0.Add(-time.Hour)},
	}

	tests := []struct {
		name        string
		missing     bool
		byUsername  bool
		key         string
		wantFound   bool
		wantSubject string
		wantGroups  []string
		wantCount   int // ByUsername: how many subjects carry the name
	}{
		{name: "Lookup finds a subject", key: "sub-alice", wantFound: true, wantSubject: "sub-alice", wantGroups: []string{"/llm"}},
		{name: "Lookup of an unknown subject", key: "sub-nobody"},
		{name: "Lookup with no ConfigMap", missing: true, key: "sub-alice"},
		{name: "ByUsername finds the record", byUsername: true, key: "alice", wantFound: true, wantSubject: "sub-alice", wantGroups: []string{"/llm"}, wantCount: 1},
		{name: "ByUsername picks the newest of two subjects", byUsername: true, key: "bob", wantFound: true, wantSubject: "sub-bob", wantGroups: []string{"/team-b"}, wantCount: 2},
		{name: "ByUsername of an unknown name", byUsername: true, key: "carol"},
		{name: "ByUsername of an empty name", byUsername: true, key: ""},
		{name: "ByUsername with no ConfigMap", missing: true, byUsername: true, key: "alice"},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var objs []client.Object
			if !tc.missing {
				objs = append(objs, identitiesCM(t, records))
			}
			r := NewConfigMapRecorder(newFakeKube(t, &writeCounter{}, objs...), recNamespace, recName, func() time.Time { return t0 })

			var got Seen
			var found bool
			var err error
			if tc.byUsername {
				var n int
				got, n, err = r.ByUsername(context.Background(), tc.key)
				found = n > 0
				if n != tc.wantCount {
					t.Errorf("ByUsername count = %d, want %d", n, tc.wantCount)
				}
			} else {
				got, found, err = r.Lookup(context.Background(), tc.key)
			}
			if err != nil {
				t.Fatalf("lookup: %v", err)
			}
			if found != tc.wantFound {
				t.Fatalf("found = %v, want %v", found, tc.wantFound)
			}
			if !found {
				return
			}
			if got.Subject != tc.wantSubject || !slices.Equal(got.Groups, tc.wantGroups) {
				t.Errorf("got %+v, want subject %q groups %v", got, tc.wantSubject, tc.wantGroups)
			}
		})
	}
}

// What Record wrote is what Lookup and ByUsername answer.
func TestConfigMapRecorderRecordThenLookup(t *testing.T) {
	r := NewConfigMapRecorder(newFakeKube(t, &writeCounter{}), recNamespace, recName, func() time.Time { return t0 })
	if err := r.Record(context.Background(), Seen{Subject: "sub-alice", Username: "alice", Groups: []string{"/llm"}}); err != nil {
		t.Fatal(err)
	}
	for _, by := range []string{"subject", "username"} {
		var got Seen
		var ok bool
		var err error
		if by == "subject" {
			got, ok, err = r.Lookup(context.Background(), "sub-alice")
		} else {
			var n int
			got, n, err = r.ByUsername(context.Background(), "alice")
			ok = n == 1
		}
		if err != nil || !ok || got.Subject != "sub-alice" || got.Username != "alice" || !got.RecordedAt.Equal(t0) {
			t.Errorf("by %s: %+v %v %v", by, got, ok, err)
		}
	}
}

// getCounter counts the Gets of the identities ConfigMap that reach the fake
// API server, and fails the next failGets of them.
type getCounter struct {
	mu       sync.Mutex
	gets     int
	failGets int
}

func (g *getCounter) count() int {
	g.mu.Lock()
	defer g.mu.Unlock()
	return g.gets
}

func (g *getCounter) failNext(n int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.failGets = n
}

func (g *getCounter) funcs() interceptor.Funcs {
	return interceptor.Funcs{
		Get: func(ctx context.Context, c client.WithWatch, key client.ObjectKey, obj client.Object, opts ...client.GetOption) error {
			g.mu.Lock()
			g.gets++
			fail := g.failGets > 0
			if fail {
				g.failGets--
			}
			g.mu.Unlock()
			if fail {
				return apierrors.NewServiceUnavailable("apiserver down")
			}
			time.Sleep(5 * time.Millisecond) // so concurrent lookups overlap
			return c.Get(ctx, key, obj, opts...)
		},
	}
}

// Lookups read the identities ConfigMap through one snapshot kept for
// SnapshotTTL, so the key-owner lookup costs at most one API read every few
// seconds however many lookups arrive.
func TestConfigMapRecorderSnapshot(t *testing.T) {
	records := map[string]Seen{"sub-alice": {Username: "alice", Groups: []string{"/llm"}, RecordedAt: t0}}

	type step struct {
		advance    time.Duration // move the recorder's clock first
		failGets   int           // the next Gets fail
		concurrent int           // lookups run at once (1 when 0)
		byUsername bool
		record     *Seen    // a Record instead of a lookup
		external   []string // first, another writer sets alice's groups in the ConfigMap
		wantErr    bool
		wantGroups []string // what the lookup answers
		wantGets   int      // Gets so far, Record's own included
		wantWarns  int      // failed-refresh warnings logged so far
	}
	tests := []struct {
		name  string
		steps []step
	}{
		{
			name: "concurrent lookups inside the TTL share one read",
			steps: []step{
				{concurrent: 20, wantGroups: []string{"/llm"}, wantGets: 1},
				{advance: SnapshotTTL - time.Millisecond, byUsername: true, wantGroups: []string{"/llm"}, wantGets: 1},
			},
		},
		{
			name: "after the TTL a lookup reads again",
			steps: []step{
				{wantGroups: []string{"/llm"}, wantGets: 1},
				{advance: SnapshotTTL, wantGroups: []string{"/llm"}, wantGets: 2},
				{wantGroups: []string{"/llm"}, wantGets: 2},
			},
		},
		{
			name: "a write is visible to the next lookup",
			steps: []step{
				{wantGroups: []string{"/llm"}, wantGets: 1},
				{record: &Seen{Subject: "sub-alice", Username: "alice", Groups: []string{"/team-b"}}, wantGets: 2},
				{wantGroups: []string{"/team-b"}, wantGets: 3},
				{byUsername: true, wantGroups: []string{"/team-b"}, wantGets: 3},
			},
		},
		{
			name: "never read and a failing read: the error, retried on the next call",
			steps: []step{
				{failGets: 1, wantErr: true, wantGets: 1},
				{wantGroups: []string{"/llm"}, wantGets: 2},
			},
		},
		{
			name: "a warm snapshot and a failing read: the old data, no error",
			steps: []step{
				{wantGroups: []string{"/llm"}, wantGets: 1},
				{advance: SnapshotTTL, failGets: 1, external: []string{"/team-b"}, wantGroups: []string{"/llm"}, wantGets: 2, wantWarns: 1},
				// The failed read waits SnapshotTTL before the next try.
				{concurrent: 5, advance: SnapshotTTL - time.Millisecond, wantGroups: []string{"/llm"}, wantGets: 2, wantWarns: 1},
				{advance: time.Millisecond, failGets: 1, wantGroups: []string{"/llm"}, wantGets: 3, wantWarns: 2},
			},
		},
		{
			name: "after an outage a good read serves the new data",
			steps: []step{
				{wantGroups: []string{"/llm"}, wantGets: 1},
				{advance: SnapshotTTL, failGets: 1, wantGroups: []string{"/llm"}, wantGets: 2, wantWarns: 1},
				{advance: SnapshotTTL, external: []string{"/team-b"}, wantGroups: []string{"/team-b"}, wantGets: 3, wantWarns: 1},
				{byUsername: true, wantGroups: []string{"/team-b"}, wantGets: 3, wantWarns: 1},
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var mu sync.Mutex
			now := t0
			clock := func() time.Time { mu.Lock(); defer mu.Unlock(); return now }
			gets := &getCounter{}
			scheme := runtime.NewScheme()
			if err := corev1.AddToScheme(scheme); err != nil {
				t.Fatal(err)
			}
			kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(identitiesCM(t, records)).WithInterceptorFuncs(gets.funcs()).Build()
			r := NewConfigMapRecorder(kube, recNamespace, recName, clock)
			var logs syncBuffer
			r.logger = slog.New(slog.NewTextHandler(&logs, nil))

			for i, st := range tc.steps {
				mu.Lock()
				now = now.Add(st.advance)
				mu.Unlock()
				if st.external != nil {
					changed := map[string]Seen{"sub-alice": {Username: "alice", Groups: st.external, RecordedAt: t0}}
					if err := kube.Update(context.Background(), identitiesCM(t, changed)); err != nil {
						t.Fatalf("step %d: changing the ConfigMap: %v", i, err)
					}
				}
				gets.failNext(st.failGets)
				if st.record != nil {
					if err := r.Record(context.Background(), *st.record); err != nil {
						t.Fatalf("step %d: record: %v", i, err)
					}
				} else {
					n := max(st.concurrent, 1)
					type answer struct {
						s     Seen
						found bool
						err   error
					}
					answers := make(chan answer, n)
					var wg sync.WaitGroup
					for range n {
						wg.Add(1)
						go func() {
							defer wg.Done()
							var a answer
							if st.byUsername {
								var n int
								a.s, n, a.err = r.ByUsername(context.Background(), "alice")
								a.found = n > 0
							} else {
								a.s, a.found, a.err = r.Lookup(context.Background(), "sub-alice")
							}
							answers <- a
						}()
					}
					wg.Wait()
					close(answers)
					for a := range answers {
						if (a.err != nil) != st.wantErr {
							t.Fatalf("step %d: err = %v, want error %v", i, a.err, st.wantErr)
						}
						if !st.wantErr && (!a.found || !slices.Equal(a.s.Groups, st.wantGroups)) {
							t.Errorf("step %d: got %+v found %v, want groups %v", i, a.s, a.found, st.wantGroups)
						}
					}
				}
				if got := gets.count(); got != st.wantGets {
					t.Errorf("step %d: %d Gets so far, want %d", i, got, st.wantGets)
				}
				if got := strings.Count(logs.String(), "level=WARN"); got != st.wantWarns {
					t.Errorf("step %d: %d warnings logged, want %d:\n%s", i, got, st.wantWarns, logs.String())
				}
				if strings.Contains(logs.String(), "/team-b") || strings.Contains(logs.String(), "alice") {
					t.Errorf("step %d: the log carries record content:\n%s", i, logs.String())
				}
			}
		})
	}
}

// syncBuffer is a bytes.Buffer safe for concurrent writers.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

// Many people signing in at once: one replica's writes never conflict with
// each other, so none of them needs a retry and none is lost.
func TestConfigMapRecorderConcurrentRecords(t *testing.T) {
	tests := []struct {
		name    string
		people  int
		missing bool
	}{
		{name: "20 people, no ConfigMap yet", people: 20, missing: true},
		{name: "20 people, existing ConfigMap", people: 20},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			var objs []client.Object
			if !tc.missing {
				objs = append(objs, identitiesCM(t, map[string]Seen{}))
			}
			w := &writeCounter{}
			kube := newFakeKube(t, w, objs...)
			r := NewConfigMapRecorder(kube, recNamespace, recName, func() time.Time { return t0 })

			errs := make(chan error, tc.people)
			var wg sync.WaitGroup
			for i := range tc.people {
				wg.Add(1)
				go func() {
					defer wg.Done()
					errs <- r.Record(context.Background(), Seen{Subject: fmt.Sprintf("sub-%d", i), Username: fmt.Sprintf("user-%d", i), Groups: []string{"/llm"}})
				}()
			}
			wg.Wait()
			close(errs)
			for err := range errs {
				if err != nil {
					t.Errorf("record: %v", err)
				}
			}
			if w.creates+w.updates != tc.people {
				t.Errorf("%d creates and %d updates, want %d writes in all (no retries)", w.creates, w.updates, tc.people)
			}
			if got := len(stored(t, kube)); got != tc.people {
				t.Errorf("%d records stored, want %d", got, tc.people)
			}
		})
	}
}

// Every write drops the records of people not seen for RecordMaxAge (the
// limit checker's GroupsMaxAge, which ignores them), so the ConfigMap holds
// the people seen in the last week rather than everyone ever seen.
func TestConfigMapRecorderDropsOldRecordsOnWrite(t *testing.T) {
	alice := Seen{Subject: "sub-alice", Username: "alice", Groups: []string{"/llm"}}
	tests := []struct {
		name     string
		age      time.Duration // how long before the write bob was recorded
		write    bool          // false: alice's record is current, nothing is written
		wantKept bool
	}{
		{name: "an hour old: kept", age: time.Hour, write: true, wantKept: true},
		{name: "a nanosecond short of the max age: kept", age: RecordMaxAge - time.Nanosecond, write: true, wantKept: true},
		{name: "exactly the max age: dropped", age: RecordMaxAge, write: true},
		{name: "30 days old: dropped", age: 30 * 24 * time.Hour, write: true},
		{name: "no write: nothing is dropped", age: 30 * 24 * time.Hour, write: false, wantKept: true},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			bob := Seen{Username: "bob", Groups: []string{"/team-b"}, RecordedAt: t0.Add(-tc.age)}
			carol := Seen{Username: "carol", Groups: []string{"/team-c"}, RecordedAt: t0.Add(-time.Minute)}
			existing := map[string]Seen{"sub-bob": bob, "sub-carol": carol}
			if !tc.write {
				existing["sub-alice"] = Seen{Username: "alice", Groups: []string{"/llm"}, RecordedAt: t0.Add(-time.Hour)}
			}
			w := &writeCounter{}
			kube := newFakeKube(t, w, identitiesCM(t, existing))
			r := NewConfigMapRecorder(kube, recNamespace, recName, func() time.Time { return t0 })

			if err := r.Record(context.Background(), alice); err != nil {
				t.Fatalf("Record: %v", err)
			}
			if got, want := w.updates, map[bool]int{true: 1, false: 0}[tc.write]; got != want {
				t.Fatalf("%d updates, want %d", got, want)
			}
			got := stored(t, kube)
			if _, ok := got["sub-bob"]; ok != tc.wantKept {
				t.Errorf("bob's record kept = %v, want %v (%v)", ok, tc.wantKept, got)
			}
			if c := got["sub-carol"]; c.Username != "carol" || !c.RecordedAt.Equal(carol.RecordedAt) {
				t.Errorf("carol's fresh record = %+v, want %+v", c, carol)
			}
			// Readers answer a fresh record as before.
			s, ok, err := r.Lookup(context.Background(), "sub-carol")
			if err != nil || !ok || s.Username != "carol" || !slices.Equal(s.Groups, []string{"/team-c"}) || !s.RecordedAt.Equal(carol.RecordedAt) {
				t.Errorf("Lookup(sub-carol) = %+v %v %v, want carol", s, ok, err)
			}
			s, n, err := r.ByUsername(context.Background(), "carol")
			if err != nil || n != 1 || s.Subject != "sub-carol" {
				t.Errorf("ByUsername(carol) = %+v %v %v, want sub-carol", s, n, err)
			}
		})
	}
}

// When the ConfigMap is full (the API server caps a ConfigMap's data at
// 1 MiB), a write fails once, is logged by the caller, and further writes
// are skipped until recordRefresh later, so requests do not queue behind
// writes bound to fail. Readers keep answering what is stored.
func TestConfigMapRecorderBacksOffWhenFull(t *testing.T) {
	tooLong := apierrors.NewInvalid(schema.GroupKind{Kind: "ConfigMap"}, recName, field.ErrorList{field.TooLong(field.NewPath(""), "", corev1.MaxSecretSize)})
	tooLarge := apierrors.NewRequestEntityTooLargeError("limit is 3145728")
	bob := Seen{Username: "bob", Groups: []string{"/team-b"}, RecordedAt: t0.Add(-time.Hour)}

	tests := []struct {
		name string
		// reject is what the API server answers an update with while full;
		// nil leaves the fake to accept it.
		reject error
		// padding is extra stored data, so the write is too big before it
		// is sent.
		padding int
		// wantFirstUpdates is how many updates the failing write sends.
		wantFirstUpdates int
	}{
		{name: "the API server rejects the data as too long", reject: tooLong, wantFirstUpdates: 1},
		{name: "the API server rejects the request as too large", reject: tooLarge, wantFirstUpdates: 1},
		{name: "too big to send: nothing is sent", padding: corev1.MaxSecretSize, wantFirstUpdates: 0},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			full := true
			updates := 0
			cm := identitiesCM(t, map[string]Seen{"sub-bob": bob})
			if tc.padding > 0 {
				cm.Data["padding"] = strings.Repeat("x", tc.padding)
			}
			scheme := runtime.NewScheme()
			if err := corev1.AddToScheme(scheme); err != nil {
				t.Fatal(err)
			}
			kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(cm).WithInterceptorFuncs(interceptor.Funcs{
				Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
					updates++
					if full && tc.reject != nil {
						return tc.reject
					}
					return c.Update(ctx, obj, opts...)
				},
			}).Build()
			now := t0
			r := NewConfigMapRecorder(kube, recNamespace, recName, func() time.Time { return now })
			seen := func(name string) Seen {
				return Seen{Subject: "sub-" + name, Username: name, Groups: []string{"/llm"}}
			}

			err := r.Record(context.Background(), seen("carol"))
			if err == nil {
				t.Fatal("first write: want an error")
			}
			if !strings.Contains(err.Error(), "full") {
				t.Errorf("first write error %q does not say the record is full", err)
			}
			if updates != tc.wantFirstUpdates {
				t.Errorf("first write sent %d updates, want %d", updates, tc.wantFirstUpdates)
			}

			// Within recordRefresh: skipped, no error, nothing sent.
			for _, step := range []struct {
				advance time.Duration
				who     string
			}{{time.Minute, "dave"}, {recordRefresh - time.Minute - time.Nanosecond, "erin"}} {
				now = now.Add(step.advance)
				if err := r.Record(context.Background(), seen(step.who)); err != nil {
					t.Errorf("%s during the back-off: %v, want it skipped", step.who, err)
				}
				if updates != tc.wantFirstUpdates {
					t.Errorf("%s during the back-off sent an update (%d)", step.who, updates)
				}
			}
			// Reads still answer what is stored.
			if s, ok, err := r.Lookup(context.Background(), "sub-bob"); err != nil || !ok || s.Username != "bob" {
				t.Errorf("Lookup during the back-off = %+v %v %v", s, ok, err)
			}

			// At recordRefresh after the failure, the next write is tried again.
			now = t0.Add(recordRefresh)
			full = false
			if tc.padding > 0 {
				var cur corev1.ConfigMap
				if err := kube.Get(context.Background(), client.ObjectKey{Namespace: recNamespace, Name: recName}, &cur); err != nil {
					t.Fatal(err)
				}
				delete(cur.Data, "padding")
				if err := kube.Update(context.Background(), &cur); err != nil {
					t.Fatal(err)
				}
				updates--
			}
			if err := r.Record(context.Background(), seen("frank")); err != nil {
				t.Fatalf("after the back-off: %v", err)
			}
			if updates != tc.wantFirstUpdates+1 {
				t.Errorf("after the back-off: %d updates, want %d", updates, tc.wantFirstUpdates+1)
			}
			if _, ok := stored(t, kube)["sub-frank"]; !ok {
				t.Error("frank's record was not written after the back-off")
			}
		})
	}
}

// A request waiting for another write gives up when its context ends,
// rather than queueing behind a slow API server.
func TestConfigMapRecorderWriteWaitRespectsContext(t *testing.T) {
	tests := []struct {
		name string
		ctx  func() (context.Context, context.CancelFunc)
		want error
	}{
		{name: "deadline passes while waiting", want: context.DeadlineExceeded, ctx: func() (context.Context, context.CancelFunc) {
			return context.WithTimeout(context.Background(), 50*time.Millisecond)
		}},
		{name: "client goes away while waiting", want: context.Canceled, ctx: func() (context.Context, context.CancelFunc) {
			ctx, cancel := context.WithCancel(context.Background())
			time.AfterFunc(50*time.Millisecond, cancel)
			return ctx, cancel
		}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			release := make(chan struct{})
			entered := make(chan struct{})
			scheme := runtime.NewScheme()
			if err := corev1.AddToScheme(scheme); err != nil {
				t.Fatal(err)
			}
			var once sync.Once
			kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(identitiesCM(t, map[string]Seen{})).WithInterceptorFuncs(interceptor.Funcs{
				Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
					once.Do(func() { close(entered); <-release })
					return c.Update(ctx, obj, opts...)
				},
			}).Build()
			r := NewConfigMapRecorder(kube, recNamespace, recName, func() time.Time { return t0 })

			done := make(chan error, 1)
			go func() { done <- r.Record(context.Background(), Seen{Subject: "sub-alice", Username: "alice"}) }()
			<-entered

			ctx, cancel := tc.ctx()
			defer cancel()
			start := time.Now()
			err := r.Record(ctx, Seen{Subject: "sub-bob", Username: "bob"})
			if !errors.Is(err, tc.want) {
				t.Errorf("waiting write: %v, want %v", err, tc.want)
			}
			if took := time.Since(start); took > time.Second {
				t.Errorf("waiting write took %v after its context ended", took)
			}
			close(release)
			if err := <-done; err != nil {
				t.Errorf("first write: %v", err)
			}
		})
	}
}
