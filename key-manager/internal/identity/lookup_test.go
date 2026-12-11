package identity

import (
	"context"
	"encoding/json"
	"errors"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	corev1 "k8s.io/api/core/v1"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/apimachinery/pkg/runtime"
	"sigs.k8s.io/controller-runtime/pkg/client/fake"

	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/secrets"
)

// fakeKeys is the key store; tests add and revoke keys as the key-manager
// would.
type fakeKeys struct {
	mu    sync.Mutex
	keys  []secrets.KeyInfo
	reads int           // ListAllKeys calls
	delay time.Duration // how long a read takes

	backfills     int           // BackfillInferredSubject calls
	backfillErr   error         // what a backfill fails with
	backfillDelay time.Duration // how long a backfill takes
}

// BackfillInferredSubject stores subject as the key's inferred subject when
// it has neither subject, as secrets.Manager does, and returns the subject
// the key then answers to.
func (f *fakeKeys) BackfillInferredSubject(_ context.Context, model, clientID, subject string) (string, error) {
	f.mu.Lock()
	f.backfills++
	err, delay := f.backfillErr, f.backfillDelay
	f.mu.Unlock()
	time.Sleep(delay)
	if err != nil {
		return "", err
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	for i, k := range f.keys {
		if k.ClientID == clientID && k.ModelName == model {
			if k.CreatorSubject != "" {
				return k.CreatorSubject, nil
			}
			if k.InferredSubject == "" {
				f.keys[i].InferredSubject = subject
			}
			return f.keys[i].InferredSubject, nil
		}
	}
	return "", errors.New("key not found")
}

func (f *fakeKeys) backfillCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.backfills
}

// subjectsOf returns a key's creator and inferred subjects.
func (f *fakeKeys) subjectsOf(clientID string) (creator, inferred string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, k := range f.keys {
		if k.ClientID == clientID {
			return k.CreatorSubject, k.InferredSubject
		}
	}
	return "", ""
}

func (f *fakeKeys) ListAllKeysIncludingRevoked(context.Context) ([]secrets.KeyInfo, error) {
	f.mu.Lock()
	f.reads++
	keys := append([]secrets.KeyInfo(nil), f.keys...)
	delay := f.delay
	f.mu.Unlock()
	time.Sleep(delay)
	return keys, nil
}

func (f *fakeKeys) revoke(clientID string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.keys = slices.DeleteFunc(f.keys, func(k secrets.KeyInfo) bool { return k.ClientID == clientID })
}

func (f *fakeKeys) readCount() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.reads
}

func (f *fakeKeys) add(k secrets.KeyInfo) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.keys = append(f.keys, k)
}

func lookupAPI(keys *fakeKeys) http.Handler {
	mux := http.NewServeMux()
	NewHandler(keys, nil).RegisterRoutes(mux)
	return mux
}

func getOwner(t *testing.T, api http.Handler, clientID string) (int, Owner) {
	t.Helper()
	rr := httptest.NewRecorder()
	api.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/internal/v1/key-owners/"+clientID, nil))
	var o Owner
	if rr.Code == http.StatusOK {
		if err := json.Unmarshal(rr.Body.Bytes(), &o); err != nil {
			t.Fatalf("decoding %s: %v", rr.Body.String(), err)
		}
	}
	return rr.Code, o
}

// The usage pipeline only sees an API key's client ID; it asks who minted the
// key so the usage can be billed to that person and their team.
func TestKeyOwnerIsTheUserWhoMintedTheKey(t *testing.T) {
	keys := &fakeKeys{keys: []secrets.KeyInfo{{
		ClientID: "user-alice-model-1", Creator: "alice", CreatorSubject: "sub-alice",
		CreatorGroups: []string{"llm-users", "team-a"},
	}}}

	code, owner := getOwner(t, lookupAPI(keys), "user-alice-model-1")

	if code != http.StatusOK {
		t.Fatalf("status = %d, want 200", code)
	}
	if owner.Subject != "sub-alice" || owner.Username != "alice" || strings.Join(owner.Groups, ",") != "llm-users,team-a" {
		t.Errorf("owner = %+v, want alice / sub-alice / [llm-users team-a]", owner)
	}
}

func TestUnknownKeyIsNotFound(t *testing.T) {
	code, _ := getOwner(t, lookupAPI(&fakeKeys{}), "user-nobody-1")
	if code != http.StatusNotFound {
		t.Errorf("status = %d, want 404", code)
	}
}

// A key's first request arrives seconds after it was minted, after the lookup
// has already answered for other keys.
func TestKeyMintedAfterEarlierLookupsIsFound(t *testing.T) {
	keys := &fakeKeys{keys: []secrets.KeyInfo{{ClientID: "user-alice-model-1", Creator: "alice", CreatorSubject: "sub-alice"}}}
	api := lookupAPI(keys)
	if code, _ := getOwner(t, api, "user-alice-model-1"); code != http.StatusOK {
		t.Fatalf("first lookup status = %d, want 200", code)
	}

	keys.add(secrets.KeyInfo{ClientID: "user-bob-model-1", Creator: "bob", CreatorSubject: "sub-bob"})

	if code, owner := getOwner(t, api, "user-bob-model-1"); code != http.StatusOK || owner.Subject != "sub-bob" {
		t.Errorf("lookup of a new key = %d %+v, want 200 with sub-bob", code, owner)
	}
}

// The gateway's access log for a key's last requests can reach the pipeline
// after the key is revoked. A client ID is never reissued, so its owner is
// still the person who minted it.
func TestRevokedKeyStillNamesItsOwner(t *testing.T) {
	keys := &fakeKeys{keys: []secrets.KeyInfo{{ClientID: "user-alice-model-1", Creator: "alice", CreatorSubject: "sub-alice"}}}
	api := lookupAPI(keys)
	if code, _ := getOwner(t, api, "user-alice-model-1"); code != http.StatusOK {
		t.Fatalf("lookup before revoke status = %d, want 200", code)
	}

	keys.revoke("user-alice-model-1")
	getOwner(t, api, "user-nobody-1") // an unknown ID makes the lookup re-read the key store

	if code, owner := getOwner(t, api, "user-alice-model-1"); code != http.StatusOK || owner.Subject != "sub-alice" {
		t.Errorf("lookup of a revoked key = %d %+v, want 200 with sub-alice", code, owner)
	}
}

// Every unknown client ID costs a read of every key from the Kubernetes API.
// Lookups arriving together share one read instead of making one each.
func TestConcurrentUnknownLookupsShareOneKeyStoreRead(t *testing.T) {
	keys := &fakeKeys{delay: 50 * time.Millisecond}
	api := lookupAPI(keys)

	var wg sync.WaitGroup
	for i := range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			getOwner(t, api, "user-nobody-"+strconv.Itoa(i))
		}()
	}
	wg.Wait()

	if reads := keys.readCount(); reads > 2 {
		t.Errorf("50 concurrent unknown lookups read the key store %d times, want at most 2", reads)
	}
}

// Unknown client IDs one after another read the key store at most once per
// interval. A lookup that would have to wait longer than its caller allows
// answers 503, so the caller retries rather than taking the key as unknown.
func TestUnknownLookupsReadTheKeyStoreAtMostOncePerInterval(t *testing.T) {
	keys := &fakeKeys{}
	h := NewHandler(keys, nil)
	h.minInterval = time.Hour
	mux := http.NewServeMux()
	h.RegisterRoutes(mux)

	if code, _ := getOwner(t, mux, "user-nobody-1"); code != http.StatusNotFound {
		t.Fatalf("first unknown lookup status = %d, want 404", code)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	rr := httptest.NewRecorder()
	mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/internal/v1/key-owners/user-nobody-2", nil).WithContext(ctx))

	if reads := keys.readCount(); reads != 1 {
		t.Errorf("key store read %d times, want 1", reads)
	}
	if rr.Code != http.StatusServiceUnavailable {
		t.Errorf("second unknown lookup status = %d, want 503", rr.Code)
	}
}

// The lookup only remembers owners in memory. After the key manager
// restarts, a key revoked before the restart must still name its owner, as
// the usage of its last requests can be processed later.
func TestKeyRevokedBeforeARestartStillNamesItsOwner(t *testing.T) {
	scheme := runtime.NewScheme()
	if err := corev1.AddToScheme(scheme); err != nil {
		t.Fatal(err)
	}
	labels := map[string]string{"llm.nebari.dev/model-name": "m"}
	kube := fake.NewClientBuilder().WithScheme(scheme).WithObjects(
		&corev1.Secret{ObjectMeta: metav1.ObjectMeta{Name: "m-api-keys", Namespace: "ns", Labels: labels}},
		&corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: "m-api-key-metadata", Namespace: "ns", Labels: labels}},
	).Build()
	keys := secrets.NewManager(kube, "ns")
	ctx := context.Background()
	created, err := keys.CreateKey(ctx, "m", secrets.Creator{Username: "alice", Subject: "sub-alice", Groups: []string{"team-a"}}, "")
	if err != nil {
		t.Fatal(err)
	}
	if err := keys.RevokeKey(ctx, "m", created.ClientID); err != nil {
		t.Fatal(err)
	}

	// A new handler: nothing remembered from before the restart.
	mux := http.NewServeMux()
	NewHandler(keys, nil).RegisterRoutes(mux)
	code, owner := getOwner(t, mux, created.ClientID)

	if code != http.StatusOK || owner.Subject != "sub-alice" || owner.Username != "alice" || strings.Join(owner.Groups, ",") != "team-a" {
		t.Errorf("lookup of a key revoked before the restart = %d %+v, want 200 with alice / sub-alice / [team-a]", code, owner)
	}
}

// A key minted while the key store is being read, and looked up before that
// read ends, is still found: the read began before the key existed, so the
// lookup can't take its answer from it.
func TestKeyMintedDuringARead(t *testing.T) {
	keys := &fakeKeys{delay: 200 * time.Millisecond}
	api := lookupAPI(keys)
	done := make(chan struct{})
	go func() { getOwner(t, api, "user-nobody-1"); close(done) }() // starts a read
	time.Sleep(50 * time.Millisecond)

	keys.add(secrets.KeyInfo{ClientID: "user-bob-model-1", Creator: "bob", CreatorSubject: "sub-bob"})
	code, owner := getOwner(t, api, "user-bob-model-1")
	<-done

	if code != http.StatusOK || owner.Subject != "sub-bob" {
		t.Errorf("lookup of a key minted during a read = %d %+v, want 200 with sub-bob", code, owner)
	}
}

// fakeRecords is the identity record: what the key manager last saw each
// person's token carry.
type fakeRecords struct {
	bySubject map[string]Seen
	err       error
}

func (f fakeRecords) Record(context.Context, Seen) error { return errors.New("not used") }

func (f fakeRecords) Lookup(_ context.Context, subject string) (Seen, bool, error) {
	if f.err != nil {
		return Seen{}, false, f.err
	}
	s, ok := f.bySubject[subject]
	return s, ok, nil
}

func (f fakeRecords) ByUsername(_ context.Context, username string) (Seen, int, error) {
	if f.err != nil {
		return Seen{}, 0, f.err
	}
	var best Seen
	n := 0
	for _, s := range f.bySubject {
		if username != "" && s.Username == username {
			if n == 0 || s.RecordedAt.After(best.RecordedAt) {
				best = s
			}
			n++
		}
	}
	return best, n, nil
}

// The limit checker limits an API-key call by the owner's groups as the key
// manager last saw them, not as they were when the key was minted, and the
// collector bills a key minted before creator subjects were stored to the
// person its creator's username names (P13, P17, Q59).
func TestKeyOwnerAnswersCurrentGroups(t *testing.T) {
	recordedAt := time.Date(2026, 12, 9, 8, 30, 0, 0, time.UTC)
	alice := Seen{Subject: "sub-alice", Username: "alice", Groups: []string{"team-b"}, RecordedAt: recordedAt}
	renamed := Seen{Subject: "sub-alice", Username: "alice.smith", Groups: []string{"team-b"}, RecordedAt: recordedAt}
	noGroups := Seen{Subject: "sub-alice", Username: "alice", Groups: []string{}, RecordedAt: recordedAt}

	tests := []struct {
		name    string
		key     secrets.KeyInfo
		records fakeRecords
		noNames bool // the handler has no identity record at all

		wantCode          int
		wantSubject       string
		wantUsername      string
		wantGroups        string // mint-time groups, comma-joined
		wantCurrentGroups []string
		wantRecorded      bool
		wantRecordedAt    *time.Time
	}{
		{
			name:     "owner seen: current groups beside the mint-time ones",
			key:      secrets.KeyInfo{ClientID: "k1", Creator: "alice", CreatorSubject: "sub-alice", CreatorGroups: []string{"team-a"}},
			records:  fakeRecords{bySubject: map[string]Seen{"sub-alice": alice}},
			wantCode: http.StatusOK, wantSubject: "sub-alice", wantUsername: "alice", wantGroups: "team-a",
			wantCurrentGroups: []string{"team-b"}, wantRecorded: true, wantRecordedAt: &recordedAt,
		},
		{
			name:     "owner seen with no groups: recorded, current groups left out",
			key:      secrets.KeyInfo{ClientID: "k1", Creator: "alice", CreatorSubject: "sub-alice", CreatorGroups: []string{"team-a"}},
			records:  fakeRecords{bySubject: map[string]Seen{"sub-alice": noGroups}},
			wantCode: http.StatusOK, wantSubject: "sub-alice", wantUsername: "alice", wantGroups: "team-a",
			wantRecorded: true, wantRecordedAt: &recordedAt,
		},
		{
			name:     "owner renamed since minting: the recorded username",
			key:      secrets.KeyInfo{ClientID: "k1", Creator: "alice", CreatorSubject: "sub-alice", CreatorGroups: []string{"team-a"}},
			records:  fakeRecords{bySubject: map[string]Seen{"sub-alice": renamed}},
			wantCode: http.StatusOK, wantSubject: "sub-alice", wantUsername: "alice.smith", wantGroups: "team-a",
			wantCurrentGroups: []string{"team-b"}, wantRecorded: true, wantRecordedAt: &recordedAt,
		},
		{
			name:     "owner never seen: not recorded, neither field",
			key:      secrets.KeyInfo{ClientID: "k1", Creator: "alice", CreatorSubject: "sub-alice", CreatorGroups: []string{"team-a"}},
			records:  fakeRecords{bySubject: map[string]Seen{"sub-bob": {Subject: "sub-bob", Username: "bob", RecordedAt: recordedAt}}},
			wantCode: http.StatusOK, wantSubject: "sub-alice", wantUsername: "alice", wantGroups: "team-a",
		},
		{
			name:     "key with no creator subject: the recorded username's subject",
			key:      secrets.KeyInfo{ClientID: "k1", Creator: "alice", CreatorGroups: []string{"team-a"}},
			records:  fakeRecords{bySubject: map[string]Seen{"sub-alice": alice}},
			wantCode: http.StatusOK, wantSubject: "sub-alice", wantUsername: "alice", wantGroups: "team-a",
			wantCurrentGroups: []string{"team-b"}, wantRecorded: true, wantRecordedAt: &recordedAt,
		},
		{
			name:     "key with no creator subject and no record: an empty subject as today",
			key:      secrets.KeyInfo{ClientID: "k1", Creator: "alice", CreatorGroups: []string{"team-a"}},
			records:  fakeRecords{bySubject: map[string]Seen{"sub-bob": {Subject: "sub-bob", Username: "bob", RecordedAt: recordedAt}}},
			wantCode: http.StatusOK, wantSubject: "", wantUsername: "alice", wantGroups: "team-a",
		},
		{
			name:     "no identity record configured: the answer of today",
			key:      secrets.KeyInfo{ClientID: "k1", Creator: "alice", CreatorGroups: []string{"team-a"}},
			noNames:  true,
			wantCode: http.StatusOK, wantSubject: "", wantUsername: "alice", wantGroups: "team-a",
		},
		{
			name:     "identity record unreadable: 503, so the caller retries",
			key:      secrets.KeyInfo{ClientID: "k1", Creator: "alice", CreatorSubject: "sub-alice", CreatorGroups: []string{"team-a"}},
			records:  fakeRecords{err: errors.New("configmaps is forbidden")},
			wantCode: http.StatusServiceUnavailable,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var names Recorder = tt.records
			if tt.noNames {
				names = nil
			}
			mux := http.NewServeMux()
			NewHandler(&fakeKeys{keys: []secrets.KeyInfo{tt.key}}, names).RegisterRoutes(mux)
			rr := httptest.NewRecorder()
			mux.ServeHTTP(rr, httptest.NewRequest(http.MethodGet, "/internal/v1/key-owners/k1", nil))

			if rr.Code != tt.wantCode {
				t.Fatalf("status = %d, want %d (body %s)", rr.Code, tt.wantCode, rr.Body.String())
			}
			if tt.wantCode != http.StatusOK {
				if strings.Contains(rr.Body.String(), "forbidden") {
					t.Errorf("body %q carries the internal error", rr.Body.String())
				}
				return
			}
			var raw map[string]json.RawMessage
			if err := json.Unmarshal(rr.Body.Bytes(), &raw); err != nil {
				t.Fatalf("decoding %s: %v", rr.Body.String(), err)
			}
			for field, want := range map[string]bool{
				"currentGroups":    tt.wantCurrentGroups != nil,
				"groupsRecordedAt": tt.wantRecordedAt != nil,
				"groupsRecorded":   true,
			} {
				if _, ok := raw[field]; ok != want {
					t.Errorf("field %q present = %v, want %v (body %s)", field, ok, want, rr.Body.String())
				}
			}
			var o Owner
			if err := json.Unmarshal(rr.Body.Bytes(), &o); err != nil {
				t.Fatal(err)
			}
			if o.ClientID != "k1" || o.Subject != tt.wantSubject || o.Username != tt.wantUsername || strings.Join(o.Groups, ",") != tt.wantGroups {
				t.Errorf("owner = %+v, want subject %q, username %q, groups %q", o, tt.wantSubject, tt.wantUsername, tt.wantGroups)
			}
			if !slices.Equal(o.CurrentGroups, tt.wantCurrentGroups) || o.GroupsRecorded != tt.wantRecorded {
				t.Errorf("currentGroups %v recorded %v, want %v %v", o.CurrentGroups, o.GroupsRecorded, tt.wantCurrentGroups, tt.wantRecorded)
			}
			if (o.GroupsRecordedAt == nil) != (tt.wantRecordedAt == nil) || (o.GroupsRecordedAt != nil && !o.GroupsRecordedAt.Equal(*tt.wantRecordedAt)) {
				t.Errorf("groupsRecordedAt = %v, want %v", o.GroupsRecordedAt, tt.wantRecordedAt)
			}
		})
	}
}

// Owners are remembered for good, but a person's current groups change: a
// second lookup of the same key answers the record as it is now.
func TestKeyOwnerCurrentGroupsAreNotRemembered(t *testing.T) {
	recordedAt := time.Date(2026, 12, 9, 8, 30, 0, 0, time.UTC)
	records := fakeRecords{bySubject: map[string]Seen{"sub-alice": {Subject: "sub-alice", Username: "alice", Groups: []string{"team-a"}, RecordedAt: recordedAt}}}
	mux := http.NewServeMux()
	NewHandler(&fakeKeys{keys: []secrets.KeyInfo{{ClientID: "k1", Creator: "alice", CreatorSubject: "sub-alice"}}}, records).RegisterRoutes(mux)
	if _, o := getOwner(t, mux, "k1"); !slices.Equal(o.CurrentGroups, []string{"team-a"}) {
		t.Fatalf("first lookup currentGroups = %v, want [team-a]", o.CurrentGroups)
	}

	records.bySubject["sub-alice"] = Seen{Subject: "sub-alice", Username: "alice", Groups: []string{"team-b"}, RecordedAt: recordedAt.Add(time.Hour)}

	if _, o := getOwner(t, mux, "k1"); !slices.Equal(o.CurrentGroups, []string{"team-b"}) {
		t.Errorf("second lookup currentGroups = %v, want [team-b]", o.CurrentGroups)
	}
}

// A key minted before creator subjects were stored is billed and limited as
// the person its creator's username names in the identity record. The
// record drops people it has not seen for RecordMaxAge, so the first lookup
// that finds exactly one such person stores their subject on the key as its
// inferred subject (never as its creator subject), and the key keeps its
// owner after that (P13, P17, Q59).
func TestKeyOwnerBackfillsAnOlderKeysSubject(t *testing.T) {
	recordedAt := time.Date(2026, 12, 9, 8, 30, 0, 0, time.UTC)
	alice := Seen{Subject: "sub-alice", Username: "alice", Groups: []string{"team-b"}, RecordedAt: recordedAt}
	older := secrets.KeyInfo{ClientID: "k1", Creator: "alice", CreatorGroups: []string{"team-a"}, ModelName: "m"}
	minted := older
	minted.CreatorSubject = "sub-alice"
	inferred := older
	inferred.InferredSubject = "sub-alice"
	// alice's username, earlier carried by another subject.
	earlierAlice := Seen{Subject: "sub-earlier", Username: "alice", Groups: []string{"team-c"}, RecordedAt: recordedAt.Add(-time.Hour)}

	tests := []struct {
		name    string
		key     secrets.KeyInfo
		records map[string]Seen
		fail    error         // the backfill write fails with this
		slow    time.Duration // the backfill write takes this long

		wantSubject      string // the first answer's subject
		wantInferred     string // the key's inferred subject afterwards
		wantBackfills    int
		wantWarns        int
		wantLaterSubject string // after the record drops alice, and after a restart
	}{
		{
			name: "older key: its owner is stored on the first lookup and answered once the record drops them",
			key:  older, records: map[string]Seen{"sub-alice": alice},
			wantSubject: "sub-alice", wantInferred: "sub-alice", wantBackfills: 1, wantLaterSubject: "sub-alice",
		},
		{
			name: "key minted with a subject: nothing stored",
			key:  minted, records: map[string]Seen{"sub-alice": alice},
			wantSubject: "sub-alice", wantLaterSubject: "sub-alice",
		},
		{
			name: "key with an inferred subject: answered from it, nothing stored",
			key:  inferred, records: map[string]Seen{"sub-alice": alice},
			wantSubject: "sub-alice", wantInferred: "sub-alice", wantLaterSubject: "sub-alice",
		},
		{
			name: "older key with no record for its username: nothing stored",
			key:  older, records: map[string]Seen{},
			wantSubject: "", wantLaterSubject: "",
		},
		{
			name: "two subjects carry the username: answered as the newer, nothing stored",
			key:  older, records: map[string]Seen{"sub-alice": alice, "sub-earlier": earlierAlice},
			wantSubject: "sub-alice", wantLaterSubject: "",
		},
		{
			name: "the backfill fails: answered from the record, warned once",
			key:  older, records: map[string]Seen{"sub-alice": alice}, fail: errors.New("configmaps is forbidden"),
			wantSubject: "sub-alice", wantBackfills: 1, wantWarns: 1, wantLaterSubject: "",
		},
		{
			name: "a slow backfill does not hold up the answer",
			key:  older, records: map[string]Seen{"sub-alice": alice}, slow: 2 * time.Second,
			wantSubject: "sub-alice", wantInferred: "sub-alice", wantBackfills: 1, wantLaterSubject: "sub-alice",
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			keys := &fakeKeys{keys: []secrets.KeyInfo{tt.key}, backfillErr: tt.fail, backfillDelay: tt.slow}
			records := fakeRecords{bySubject: map[string]Seen{}}
			for k, v := range tt.records {
				records.bySubject[k] = v
			}
			var logs syncBuffer
			h := NewHandler(keys, records)
			h.logger = slog.New(slog.NewTextHandler(&logs, nil))
			mux := http.NewServeMux()
			h.RegisterRoutes(mux)

			start := time.Now()
			code, o := getOwner(t, mux, "k1")
			if took := time.Since(start); took > time.Second {
				t.Errorf("the first lookup took %v, want it not to wait for the backfill", took)
			}
			if code != http.StatusOK || o.Subject != tt.wantSubject {
				t.Fatalf("first lookup: status %d subject %q, want 200 %q", code, o.Subject, tt.wantSubject)
			}
			// A second lookup while the record still holds alice: no second
			// write for a key that is being, or has been, backfilled.
			if _, o := getOwner(t, mux, "k1"); o.Subject != tt.wantSubject {
				t.Errorf("second lookup subject %q, want %q", o.Subject, tt.wantSubject)
			}
			h.waitBackfills()
			if creator, inferred := keys.subjectsOf("k1"); creator != tt.key.CreatorSubject || inferred != tt.wantInferred {
				t.Errorf("the key's subjects = creator %q inferred %q, want %q %q", creator, inferred, tt.key.CreatorSubject, tt.wantInferred)
			}
			if got := keys.backfillCount(); got != tt.wantBackfills {
				t.Errorf("%d backfill writes, want %d", got, tt.wantBackfills)
			}
			if got := strings.Count(logs.String(), "level=WARN"); got != tt.wantWarns {
				t.Errorf("%d warnings, want %d:\n%s", got, tt.wantWarns, logs.String())
			}
			if strings.Contains(logs.String(), "team-") {
				t.Errorf("the log carries record content:\n%s", logs.String())
			}

			// 30 days on, the record has dropped alice.
			clear(records.bySubject)
			if _, o := getOwner(t, mux, "k1"); o.Subject != tt.wantLaterSubject || o.GroupsRecorded {
				t.Errorf("after the record dropped alice: subject %q recorded %v, want %q false", o.Subject, o.GroupsRecorded, tt.wantLaterSubject)
			}
			restarted := http.NewServeMux()
			NewHandler(keys, records).RegisterRoutes(restarted)
			if _, o := getOwner(t, restarted, "k1"); o.Subject != tt.wantLaterSubject {
				t.Errorf("after a restart: subject %q, want %q", o.Subject, tt.wantLaterSubject)
			}
		})
	}
}

// A key-store read that started before a backfill was written must not
// take the backfilled subject away again: a subject is never removed. A
// read made after it answers the stored one.
func TestKeyOwnerBackfilledSubjectSurvivesALaterRead(t *testing.T) {
	recordedAt := time.Date(2026, 12, 9, 8, 30, 0, 0, time.UTC)
	bob := secrets.KeyInfo{ClientID: "k2", Creator: "bob", CreatorSubject: "sub-bob", ModelName: "m"}
	tests := []struct {
		name string
		k1   secrets.KeyInfo // k1 as the later read sees it
	}{
		{name: "a read that started before the backfill", k1: secrets.KeyInfo{ClientID: "k1", Creator: "alice", ModelName: "m"}},
		{name: "a read after the backfill", k1: secrets.KeyInfo{ClientID: "k1", Creator: "alice", InferredSubject: "sub-alice", ModelName: "m"}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			keys := &fakeKeys{keys: []secrets.KeyInfo{{ClientID: "k1", Creator: "alice", ModelName: "m"}}}
			records := fakeRecords{bySubject: map[string]Seen{"sub-alice": {Subject: "sub-alice", Username: "alice", RecordedAt: recordedAt}}}
			h := NewHandler(keys, records)
			h.minInterval = 0
			mux := http.NewServeMux()
			h.RegisterRoutes(mux)
			if _, o := getOwner(t, mux, "k1"); o.Subject != "sub-alice" {
				t.Fatalf("first lookup subject %q, want sub-alice", o.Subject)
			}
			h.waitBackfills()

			// An unknown key (k2) makes the handler read the key store again.
			h.keys = &fakeKeys{keys: []secrets.KeyInfo{tc.k1, bob}}
			if code, _ := getOwner(t, mux, "k2"); code != http.StatusOK {
				t.Fatalf("k2: status %d", code)
			}
			clear(records.bySubject)
			if _, o := getOwner(t, mux, "k1"); o.Subject != "sub-alice" {
				t.Errorf("after the read: subject %q, want sub-alice", o.Subject)
			}
		})
	}
}
