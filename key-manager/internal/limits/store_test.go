package limits

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"sync"
	"testing"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"k8s.io/apimachinery/pkg/runtime/schema"
	"sigs.k8s.io/controller-runtime/pkg/client"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"
	"sigs.k8s.io/controller-runtime/pkg/client/interceptor"

	sharedlimits "github.com/nebari-dev/llm-serving-pack/shared/limits"
	"github.com/nebari-dev/llm-serving-pack/shared/oidc"
)

const (
	storeNamespace = "llm"
	storeName      = "pack-limits"
)

func amount(t *testing.T, s string) *sharedlimits.Amount {
	t.Helper()
	a, err := sharedlimits.ParseAmount(s)
	if err != nil {
		t.Fatal(err)
	}
	return &a
}

// writeCounter counts the Creates and Updates that reach the fake API server.
// Before each of the first len(before) Updates it runs the next function of
// before (another writer changing the ConfigMap) and then answers that
// Update with a resourceVersion conflict, as the API server would.
type writeCounter struct {
	creates, updates int
	before           []func(ctx context.Context, c client.WithWatch) error
}

func (w *writeCounter) funcs() interceptor.Funcs {
	return interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			w.creates++
			return c.Create(ctx, obj, opts...)
		},
		Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			w.updates++
			if len(w.before) > 0 {
				f := w.before[0]
				w.before = w.before[1:]
				if err := f(ctx, c); err != nil {
					return err
				}
				// The object the store read is now stale: its update
				// carries the old resourceVersion and conflicts.
			}
			return c.Update(ctx, obj, opts...)
		},
	}
}

func newFakeKube(t *testing.T, funcs interceptor.Funcs, objs ...client.Object) client.WithWatch {
	t.Helper()
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	return fake.NewClientBuilder().WithScheme(scheme).WithObjects(objs...).WithInterceptorFuncs(funcs).Build()
}

func limitsCM(t *testing.T, s sharedlimits.Set) *corev1.ConfigMap {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: storeName, Namespace: storeNamespace},
		Data:       map[string]string{LimitsKey: string(b)},
	}
}

// storedSet reads limits.json straight from the fake API server.
func storedSet(t *testing.T, c client.Client) sharedlimits.Set {
	t.Helper()
	var cm corev1.ConfigMap
	if err := c.Get(context.Background(), client.ObjectKey{Namespace: storeNamespace, Name: storeName}, &cm); err != nil {
		t.Fatalf("reading the limits ConfigMap: %v", err)
	}
	var s sharedlimits.Set
	if err := json.Unmarshal([]byte(cm.Data[LimitsKey]), &s); err != nil {
		t.Fatalf("decoding %s: %v", LimitsKey, err)
	}
	return s
}

// setJSON renders a Set as JSON, so two Sets compare by what is stored
// (big.Rat values compare by value, not by pointer).
func setJSON(t *testing.T, s sharedlimits.Set) string {
	t.Helper()
	b, err := json.Marshal(s)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestConfigMapStoreLoad(t *testing.T) {
	full := sharedlimits.Set{
		Default: &sharedlimits.Entry{Kind: sharedlimits.KindDefault, Limit: amount(t, "10")},
		Groups:  map[string]sharedlimits.Entry{"/team-a": {Kind: sharedlimits.KindGroup, Key: "/team-a", Limit: nil}},
		People:  map[string]sharedlimits.Entry{"sub-alice": {Kind: sharedlimits.KindPerson, Key: "sub-alice", Name: "alice", Limit: amount(t, "0")}},
	}
	tests := []struct {
		name    string
		objs    []client.Object
		want    sharedlimits.Set
		wantErr bool
	}{
		{name: "missing ConfigMap is an empty set"},
		{
			name: "missing key is an empty set",
			objs: []client.Object{&corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: storeName, Namespace: storeNamespace},
				Data:       map[string]string{"other": "x"},
			}},
		},
		{
			name: "empty value is an empty set",
			objs: []client.Object{&corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: storeName, Namespace: storeNamespace},
				Data:       map[string]string{LimitsKey: ""},
			}},
		},
		{name: "stored set is read back", objs: []client.Object{limitsCM(t, full)}, want: full},
		{
			name: "unparseable limits.json is an error",
			objs: []client.Object{&corev1.ConfigMap{
				ObjectMeta: metav1.ObjectMeta{Name: storeName, Namespace: storeNamespace},
				Data:       map[string]string{LimitsKey: "{not json"},
			}},
			wantErr: true,
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			s := NewConfigMapStore(newFakeKube(t, interceptor.Funcs{}, tc.objs...), storeNamespace, storeName)
			got, err := s.Load(context.Background())
			if tc.wantErr {
				if err == nil {
					t.Fatal("Load: want an error")
				}
				return
			}
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if g, w := setJSON(t, got), setJSON(t, tc.want); g != w {
				t.Errorf("Load = %s, want %s", g, w)
			}
		})
	}
}

func TestConfigMapStorePut(t *testing.T) {
	existing := sharedlimits.Set{
		Default: &sharedlimits.Entry{Kind: sharedlimits.KindDefault, Limit: amount(t, "5")},
		Groups:  map[string]sharedlimits.Entry{"/team-b": {Kind: sharedlimits.KindGroup, Key: "/team-b", Limit: amount(t, "20")}},
		People:  map[string]sharedlimits.Entry{"sub-bob": {Kind: sharedlimits.KindPerson, Key: "sub-bob", Name: "bob", Limit: amount(t, "1.5")}},
	}
	tests := []struct {
		name        string
		existing    *sharedlimits.Set // nil: no ConfigMap
		put         sharedlimits.Entry
		wantCreates int
		wantUpdates int
		want        sharedlimits.Set
	}{
		{
			name:        "default into a missing ConfigMap creates it",
			put:         sharedlimits.Entry{Kind: sharedlimits.KindDefault, Limit: amount(t, "10")},
			wantCreates: 1,
			want:        sharedlimits.Set{Default: &sharedlimits.Entry{Kind: sharedlimits.KindDefault, Limit: amount(t, "10")}},
		},
		{
			name:        "group into a missing ConfigMap creates it",
			put:         sharedlimits.Entry{Kind: sharedlimits.KindGroup, Key: "/team-a", Limit: amount(t, "10.50")},
			wantCreates: 1,
			want:        sharedlimits.Set{Groups: map[string]sharedlimits.Entry{"/team-a": {Kind: sharedlimits.KindGroup, Key: "/team-a", Limit: amount(t, "10.5")}}},
		},
		{
			name:        "person into a missing ConfigMap creates it",
			put:         sharedlimits.Entry{Kind: sharedlimits.KindPerson, Key: "sub-alice", Name: "alice", Limit: amount(t, "0")},
			wantCreates: 1,
			want:        sharedlimits.Set{People: map[string]sharedlimits.Entry{"sub-alice": {Kind: sharedlimits.KindPerson, Key: "sub-alice", Name: "alice", Limit: amount(t, "0")}}},
		},
		{
			name:        "no-limit entry is kept as null",
			put:         sharedlimits.Entry{Kind: sharedlimits.KindPerson, Key: "sub-alice"},
			wantCreates: 1,
			want:        sharedlimits.Set{People: map[string]sharedlimits.Entry{"sub-alice": {Kind: sharedlimits.KindPerson, Key: "sub-alice"}}},
		},
		{
			name:        "default replaces the old default and keeps the rest",
			existing:    &existing,
			put:         sharedlimits.Entry{Kind: sharedlimits.KindDefault, Limit: amount(t, "7")},
			wantUpdates: 1,
			want: sharedlimits.Set{
				Default: &sharedlimits.Entry{Kind: sharedlimits.KindDefault, Limit: amount(t, "7")},
				Groups:  existing.Groups,
				People:  existing.People,
			},
		},
		{
			name:        "group is added beside the others",
			existing:    &existing,
			put:         sharedlimits.Entry{Kind: sharedlimits.KindGroup, Key: "/team-a", Limit: amount(t, "3")},
			wantUpdates: 1,
			want: sharedlimits.Set{
				Default: existing.Default,
				Groups: map[string]sharedlimits.Entry{
					"/team-a": {Kind: sharedlimits.KindGroup, Key: "/team-a", Limit: amount(t, "3")},
					"/team-b": existing.Groups["/team-b"],
				},
				People: existing.People,
			},
		},
		{
			name:        "person replaces their own entry",
			existing:    &existing,
			put:         sharedlimits.Entry{Kind: sharedlimits.KindPerson, Key: "sub-bob", Name: "bobby", Limit: amount(t, "2")},
			wantUpdates: 1,
			want: sharedlimits.Set{
				Default: existing.Default,
				Groups:  existing.Groups,
				People:  map[string]sharedlimits.Entry{"sub-bob": {Kind: sharedlimits.KindPerson, Key: "sub-bob", Name: "bobby", Limit: amount(t, "2")}},
			},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := &writeCounter{}
			var objs []client.Object
			if tc.existing != nil {
				objs = append(objs, limitsCM(t, *tc.existing))
			}
			kube := newFakeKube(t, w.funcs(), objs...)
			s := NewConfigMapStore(kube, storeNamespace, storeName)

			if err := s.Put(context.Background(), tc.put); err != nil {
				t.Fatalf("Put: %v", err)
			}
			if w.creates != tc.wantCreates || w.updates != tc.wantUpdates {
				t.Errorf("writes: %d creates, %d updates; want %d, %d", w.creates, w.updates, tc.wantCreates, tc.wantUpdates)
			}
			if g, want := setJSON(t, storedSet(t, kube)), setJSON(t, tc.want); g != want {
				t.Errorf("stored %s, want %s", g, want)
			}
			got, err := s.Load(context.Background())
			if err != nil {
				t.Fatalf("Load: %v", err)
			}
			if g, want := setJSON(t, got), setJSON(t, tc.want); g != want {
				t.Errorf("Load after Put = %s, want %s", g, want)
			}
		})
	}
}

func TestConfigMapStoreDelete(t *testing.T) {
	existing := sharedlimits.Set{
		Default: &sharedlimits.Entry{Kind: sharedlimits.KindDefault, Limit: amount(t, "5")},
		Groups:  map[string]sharedlimits.Entry{"/team-b": {Kind: sharedlimits.KindGroup, Key: "/team-b", Limit: amount(t, "20")}},
		People:  map[string]sharedlimits.Entry{"sub-bob": {Kind: sharedlimits.KindPerson, Key: "sub-bob", Name: "bob", Limit: amount(t, "1.5")}},
	}
	tests := []struct {
		name        string
		existing    *sharedlimits.Set // nil: no ConfigMap
		kind        sharedlimits.Kind
		key         string
		wantUpdates int
		want        *sharedlimits.Set // nil: still no ConfigMap
	}{
		{name: "absent default with no ConfigMap", kind: sharedlimits.KindDefault},
		{name: "absent group with no ConfigMap", kind: sharedlimits.KindGroup, key: "/team-a"},
		{name: "absent person with no ConfigMap", kind: sharedlimits.KindPerson, key: "sub-alice"},
		{
			name:     "absent group writes nothing",
			existing: &existing,
			kind:     sharedlimits.KindGroup,
			key:      "/team-a",
			want:     &existing,
		},
		{
			name:     "absent person writes nothing",
			existing: &existing,
			kind:     sharedlimits.KindPerson,
			key:      "sub-alice",
			want:     &existing,
		},
		{
			name:     "absent default writes nothing",
			existing: &sharedlimits.Set{People: existing.People},
			kind:     sharedlimits.KindDefault,
			want:     &sharedlimits.Set{People: existing.People},
		},
		{
			name:        "default is removed, the rest kept",
			existing:    &existing,
			kind:        sharedlimits.KindDefault,
			wantUpdates: 1,
			want:        &sharedlimits.Set{Groups: existing.Groups, People: existing.People},
		},
		{
			name:        "group is removed, the rest kept",
			existing:    &existing,
			kind:        sharedlimits.KindGroup,
			key:         "/team-b",
			wantUpdates: 1,
			want:        &sharedlimits.Set{Default: existing.Default, People: existing.People},
		},
		{
			name:        "person is removed, the rest kept",
			existing:    &existing,
			kind:        sharedlimits.KindPerson,
			key:         "sub-bob",
			wantUpdates: 1,
			want:        &sharedlimits.Set{Default: existing.Default, Groups: existing.Groups},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := &writeCounter{}
			var objs []client.Object
			if tc.existing != nil {
				objs = append(objs, limitsCM(t, *tc.existing))
			}
			kube := newFakeKube(t, w.funcs(), objs...)
			s := NewConfigMapStore(kube, storeNamespace, storeName)

			if err := s.Delete(context.Background(), tc.kind, tc.key); err != nil {
				t.Fatalf("Delete: %v", err)
			}
			if w.creates != 0 || w.updates != tc.wantUpdates {
				t.Errorf("writes: %d creates, %d updates; want 0, %d", w.creates, w.updates, tc.wantUpdates)
			}
			if tc.want == nil {
				var cm corev1.ConfigMap
				err := kube.Get(context.Background(), client.ObjectKey{Namespace: storeNamespace, Name: storeName}, &cm)
				if !apierrors.IsNotFound(err) {
					t.Errorf("ConfigMap after Delete: err %v, want not found", err)
				}
				return
			}
			if g, want := setJSON(t, storedSet(t, kube)), setJSON(t, *tc.want); g != want {
				t.Errorf("stored %s, want %s", g, want)
			}
		})
	}
}

// DeleteGroup removes the group under its normalised key and under any key
// that normalises to it in form (an entry stored before a change of
// groupsClaimForm), all in one update; a deeper group is kept.
func TestConfigMapStoreDeleteGroup(t *testing.T) {
	g := func(key string) sharedlimits.Entry {
		return sharedlimits.Entry{Kind: sharedlimits.KindGroup, Key: key, Limit: amount(t, "1")}
	}
	tests := []struct {
		name        string
		existing    *sharedlimits.Set // nil: no ConfigMap
		group       string
		form        oidc.GroupForm
		wantUpdates int
		want        *sharedlimits.Set // nil: still no ConfigMap
	}{
		{name: "no ConfigMap", group: "/team-a", form: oidc.GroupFormPath},
		{
			name:     "absent writes nothing",
			existing: &sharedlimits.Set{Groups: map[string]sharedlimits.Entry{"/team-b": g("/team-b")}},
			group:    "/team-a", form: oidc.GroupFormPath,
			want: &sharedlimits.Set{Groups: map[string]sharedlimits.Entry{"/team-b": g("/team-b")}},
		},
		{
			name:     "a key stored in another form is removed",
			existing: &sharedlimits.Set{Groups: map[string]sharedlimits.Entry{"team-a": g("team-a"), "/team-a-b": g("/team-a-b")}},
			group:    "/team-a", form: oidc.GroupFormPath, wantUpdates: 1,
			want: &sharedlimits.Set{Groups: map[string]sharedlimits.Entry{"/team-a-b": g("/team-a-b")}},
		},
		{
			name: "every spelling goes in one update",
			existing: &sharedlimits.Set{Groups: map[string]sharedlimits.Entry{
				"team-a": g("team-a"), "/team-a": g("/team-a"), "//team-a/": g("//team-a/"), "/team-b": g("/team-b")}},
			group: "/team-a", form: oidc.GroupFormPath, wantUpdates: 1,
			want: &sharedlimits.Set{Groups: map[string]sharedlimits.Entry{"/team-b": g("/team-b")}},
		},
		{
			name:     "name form matches as written",
			existing: &sharedlimits.Set{Groups: map[string]sharedlimits.Entry{"/team-a": g("/team-a"), "team-a": g("team-a")}},
			group:    "team-a", form: oidc.GroupFormName, wantUpdates: 1,
			want: &sharedlimits.Set{Groups: map[string]sharedlimits.Entry{"/team-a": g("/team-a")}},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := &writeCounter{}
			var objs []client.Object
			if tc.existing != nil {
				objs = append(objs, limitsCM(t, *tc.existing))
			}
			kube := newFakeKube(t, w.funcs(), objs...)
			s := NewConfigMapStore(kube, storeNamespace, storeName)
			if err := s.DeleteGroup(context.Background(), tc.group, tc.form); err != nil {
				t.Fatalf("DeleteGroup: %v", err)
			}
			if w.creates != 0 || w.updates != tc.wantUpdates {
				t.Errorf("writes: %d creates, %d updates; want 0, %d", w.creates, w.updates, tc.wantUpdates)
			}
			if tc.want == nil {
				var cm corev1.ConfigMap
				err := kube.Get(context.Background(), client.ObjectKey{Namespace: storeNamespace, Name: storeName}, &cm)
				if !apierrors.IsNotFound(err) {
					t.Errorf("ConfigMap after DeleteGroup: err %v, want not found", err)
				}
				return
			}
			if got, want := setJSON(t, storedSet(t, kube)), setJSON(t, *tc.want); got != want {
				t.Errorf("stored %s, want %s", got, want)
			}
		})
	}
	if err := NewConfigMapStore(newFakeKube(t, interceptor.Funcs{}), storeNamespace, storeName).DeleteGroup(context.Background(), "", oidc.GroupFormPath); err == nil {
		t.Error("DeleteGroup with no group: want an error")
	}
}

// A write that loses a race to another writer is retried on a fresh read, so
// the other writer's entry survives beside this one.
func TestConfigMapStoreConflictKeepsOtherWriter(t *testing.T) {
	// otherPut is another replica (or an earlier process) putting a person.
	otherPut := func(key string) func(ctx context.Context, c client.WithWatch) error {
		return func(ctx context.Context, c client.WithWatch) error {
			var cm corev1.ConfigMap
			if err := c.Get(ctx, client.ObjectKey{Namespace: storeNamespace, Name: storeName}, &cm); err != nil {
				return err
			}
			var s sharedlimits.Set
			if err := json.Unmarshal([]byte(cm.Data[LimitsKey]), &s); err != nil {
				return err
			}
			if s.People == nil {
				s.People = map[string]sharedlimits.Entry{}
			}
			s.People[key] = sharedlimits.Entry{Kind: sharedlimits.KindPerson, Key: key, Limit: amount(t, "9")}
			b, err := json.Marshal(s)
			if err != nil {
				return err
			}
			cm.Data[LimitsKey] = string(b)
			return c.Update(ctx, &cm)
		}
	}
	base := sharedlimits.Set{Default: &sharedlimits.Entry{Kind: sharedlimits.KindDefault, Limit: amount(t, "5")}}

	tests := []struct {
		name        string
		others      []string // people another writer puts, one before each conflicting update
		op          func(ctx context.Context, s *ConfigMapStore) error
		wantUpdates int // this store's updates (the other writer's are not counted)
		wantPeople  []string
		wantDefault bool
	}{
		{
			name:   "Put retried after one conflict",
			others: []string{"sub-other"},
			op: func(ctx context.Context, s *ConfigMapStore) error {
				return s.Put(ctx, sharedlimits.Entry{Kind: sharedlimits.KindPerson, Key: "sub-alice", Limit: amount(t, "1")})
			},
			wantUpdates: 2,
			wantPeople:  []string{"sub-alice", "sub-other"},
			wantDefault: true,
		},
		{
			name:   "Put retried after two conflicts",
			others: []string{"sub-other", "sub-third"},
			op: func(ctx context.Context, s *ConfigMapStore) error {
				return s.Put(ctx, sharedlimits.Entry{Kind: sharedlimits.KindGroup, Key: "/team-a", Limit: amount(t, "1")})
			},
			wantUpdates: 3,
			wantPeople:  []string{"sub-other", "sub-third"},
			wantDefault: true,
		},
		{
			name:   "Delete retried after a conflict",
			others: []string{"sub-other"},
			op: func(ctx context.Context, s *ConfigMapStore) error {
				return s.Delete(ctx, sharedlimits.KindDefault, "")
			},
			wantUpdates: 2,
			wantPeople:  []string{"sub-other"},
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			w := &writeCounter{}
			for _, o := range tc.others {
				w.before = append(w.before, otherPut(o))
			}
			kube := newFakeKube(t, w.funcs(), limitsCM(t, base))
			s := NewConfigMapStore(kube, storeNamespace, storeName)

			if err := tc.op(context.Background(), s); err != nil {
				t.Fatalf("op: %v", err)
			}
			if w.updates != tc.wantUpdates {
				t.Errorf("updates = %d, want %d", w.updates, tc.wantUpdates)
			}
			got := storedSet(t, kube)
			var people []string
			for k := range got.People {
				people = append(people, k)
			}
			if len(people) != len(tc.wantPeople) {
				t.Errorf("people = %v, want %v", people, tc.wantPeople)
			}
			for _, p := range tc.wantPeople {
				if _, ok := got.People[p]; !ok {
					t.Errorf("person %q lost; stored %s", p, setJSON(t, got))
				}
			}
			if (got.Default != nil) != tc.wantDefault {
				t.Errorf("default present = %v, want %v", got.Default != nil, tc.wantDefault)
			}
		})
	}
}

// A create that another writer beat (AlreadyExists) is retried as an update
// of what that writer created.
func TestConfigMapStoreLostCreateRetried(t *testing.T) {
	created := false
	funcs := interceptor.Funcs{
		Create: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.CreateOption) error {
			if !created {
				created = true
				// Another writer creates the ConfigMap first.
				other := limitsCM(t, sharedlimits.Set{Groups: map[string]sharedlimits.Entry{"/team-b": {Kind: sharedlimits.KindGroup, Key: "/team-b"}}})
				if err := c.Create(ctx, other); err != nil {
					return err
				}
			}
			return c.Create(ctx, obj, opts...)
		},
	}
	kube := newFakeKube(t, funcs)
	s := NewConfigMapStore(kube, storeNamespace, storeName)
	if err := s.Put(context.Background(), sharedlimits.Entry{Kind: sharedlimits.KindGroup, Key: "/team-a", Limit: amount(t, "1")}); err != nil {
		t.Fatalf("Put: %v", err)
	}
	got := storedSet(t, kube)
	for _, g := range []string{"/team-a", "/team-b"} {
		if _, ok := got.Groups[g]; !ok {
			t.Errorf("group %q missing; stored %s", g, setJSON(t, got))
		}
	}
}

// Concurrent writes through one store never conflict with each other (one
// process holds one write lock) and every entry survives.
func TestConfigMapStoreConcurrentPuts(t *testing.T) {
	var mu sync.Mutex
	conflicts := 0
	funcs := interceptor.Funcs{
		Update: func(ctx context.Context, c client.WithWatch, obj client.Object, opts ...client.UpdateOption) error {
			err := c.Update(ctx, obj, opts...)
			if apierrors.IsConflict(err) {
				mu.Lock()
				conflicts++
				mu.Unlock()
			}
			return err
		},
	}
	kube := newFakeKube(t, funcs, limitsCM(t, sharedlimits.Set{}))
	s := NewConfigMapStore(kube, storeNamespace, storeName)

	const n = 20
	var wg sync.WaitGroup
	errs := make(chan error, n)
	for i := range n {
		wg.Add(1)
		go func() {
			defer wg.Done()
			errs <- s.Put(context.Background(), sharedlimits.Entry{Kind: sharedlimits.KindPerson, Key: fmt.Sprintf("sub-%d", i), Limit: amount(t, "1")})
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		if err != nil {
			t.Errorf("Put: %v", err)
		}
	}
	if conflicts != 0 {
		t.Errorf("%d conflicts between this process's own writes, want 0", conflicts)
	}
	if got := len(storedSet(t, kube).People); got != n {
		t.Errorf("%d people stored, want %d", got, n)
	}
}

func TestConfigMapStoreErrors(t *testing.T) {
	unreadable := &corev1.ConfigMap{
		ObjectMeta: metav1.ObjectMeta{Name: storeName, Namespace: storeNamespace},
		Data:       map[string]string{LimitsKey: "{not json"},
	}
	forbidden := interceptor.Funcs{
		Create: func(context.Context, client.WithWatch, client.Object, ...client.CreateOption) error {
			return apierrors.NewForbidden(schema.GroupResource{Resource: "configmaps"}, storeName, errors.New("no"))
		},
	}
	alwaysConflict := interceptor.Funcs{
		Update: func(_ context.Context, _ client.WithWatch, obj client.Object, _ ...client.UpdateOption) error {
			return apierrors.NewConflict(schema.GroupResource{Resource: "configmaps"}, obj.GetName(), errors.New("stale"))
		},
	}
	person := sharedlimits.Entry{Kind: sharedlimits.KindPerson, Key: "sub-alice", Limit: amount(t, "1")}

	tests := []struct {
		name      string
		objs      []client.Object
		funcs     interceptor.Funcs
		op        func(ctx context.Context, s *ConfigMapStore) error
		unchanged bool // the stored document must be left as it was
	}{
		{name: "Put of an unknown kind", op: func(ctx context.Context, s *ConfigMapStore) error {
			return s.Put(ctx, sharedlimits.Entry{Kind: "pool", Key: "x"})
		}},
		{name: "Put of a person with no key", op: func(ctx context.Context, s *ConfigMapStore) error {
			return s.Put(ctx, sharedlimits.Entry{Kind: sharedlimits.KindPerson})
		}},
		{name: "Put of a group with no key", op: func(ctx context.Context, s *ConfigMapStore) error {
			return s.Put(ctx, sharedlimits.Entry{Kind: sharedlimits.KindGroup})
		}},
		{name: "Put of a default with a key", op: func(ctx context.Context, s *ConfigMapStore) error {
			return s.Put(ctx, sharedlimits.Entry{Kind: sharedlimits.KindDefault, Key: "x"})
		}},
		{name: "Delete of an unknown kind", op: func(ctx context.Context, s *ConfigMapStore) error {
			return s.Delete(ctx, "pool", "x")
		}},
		{name: "Delete of a person with no key", op: func(ctx context.Context, s *ConfigMapStore) error {
			return s.Delete(ctx, sharedlimits.KindPerson, "")
		}},
		{name: "Delete of a default with a key", op: func(ctx context.Context, s *ConfigMapStore) error {
			return s.Delete(ctx, sharedlimits.KindDefault, "x")
		}},
		{
			name:      "Put over unreadable limits.json is refused, not overwritten",
			objs:      []client.Object{unreadable},
			op:        func(ctx context.Context, s *ConfigMapStore) error { return s.Put(ctx, person) },
			unchanged: true,
		},
		{
			name: "Delete over unreadable limits.json is refused, not overwritten",
			objs: []client.Object{unreadable},
			op: func(ctx context.Context, s *ConfigMapStore) error {
				return s.Delete(ctx, sharedlimits.KindPerson, "sub-alice")
			},
			unchanged: true,
		},
		{
			name:  "the API server refuses the write",
			funcs: forbidden,
			op:    func(ctx context.Context, s *ConfigMapStore) error { return s.Put(ctx, person) },
		},
		{
			name:  "conflicts that never end give up",
			objs:  []client.Object{limitsCM(t, sharedlimits.Set{})},
			funcs: alwaysConflict,
			op:    func(ctx context.Context, s *ConfigMapStore) error { return s.Put(ctx, person) },
		},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			kube := newFakeKube(t, tc.funcs, tc.objs...)
			s := NewConfigMapStore(kube, storeNamespace, storeName)
			if err := tc.op(context.Background(), s); err == nil {
				t.Fatal("want an error")
			}
			if tc.unchanged {
				var cm corev1.ConfigMap
				if err := kube.Get(context.Background(), client.ObjectKey{Namespace: storeNamespace, Name: storeName}, &cm); err != nil {
					t.Fatal(err)
				}
				if !reflect.DeepEqual(cm.Data, unreadable.Data) {
					t.Errorf("document changed to %v", cm.Data)
				}
			}
		})
	}
}
