package identity

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"slices"
	"sync"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	metav1 "k8s.io/apimachinery/pkg/apis/meta/v1"
	"k8s.io/client-go/util/retry"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// IdentitiesKey is the identities ConfigMap's one data key (contract P17): a
// JSON object from `sub` to {"username", "groups", "recordedAt"}.
const IdentitiesKey = "identities.json"

// recordRefresh is how old a stored record may get before a token that
// carries the same groups and name rewrites it, so a person's repeated
// requests write at most once a day and a record stays fresh while the
// person keeps coming.
const recordRefresh = 24 * time.Hour

// RecordMaxAge is how long a person's record is kept without a token
// confirming it: each write drops the records at least this old. It must
// equal the limit checker's check.GroupsMaxAge (limit-checker/internal/check),
// which ignores groups recorded that long ago, so a dropped record is one no
// limit uses. An older key (no creator subject) whose owner the key-owner
// lookup found by username while the person was in the record has that
// subject stored on it as its inferred subject, and keeps its owner after the
// record drops them; one not looked up in that time loses it.
const RecordMaxAge = 7 * 24 * time.Hour

// SnapshotTTL is how long Lookup and ByUsername reuse one read of the
// identities ConfigMap.
const SnapshotTTL = 5 * time.Second

// Seen is what the key manager last saw a person's token carry (P17).
type Seen struct {
	Subject    string    `json:"-"` // the map key in identities.json
	Username   string    `json:"username"`
	Groups     []string  `json:"groups"`
	RecordedAt time.Time `json:"recordedAt"` // the last time a token confirmed this record
}

// Recorder keeps each person's current groups and username, from the tokens
// the key manager sees. Its production implementation is ConfigMapRecorder.
type Recorder interface {
	// Record stores s when it differs from what is stored or the stored
	// record is more than a day old. s.RecordedAt is ignored: the recorder
	// stamps the time of the write.
	Record(ctx context.Context, s Seen) error
	Lookup(ctx context.Context, subject string) (Seen, bool, error)
	// ByUsername finds the record for a username, for keys with no creator
	// subject, and how many subjects' records carry the name (0: none
	// found). When two subjects carry the name, the newer record wins.
	ByUsername(ctx context.Context, username string) (Seen, int, error)
}

// ConfigMapRecorder is a Recorder over one ConfigMap (the chart's
// `<fullname>-identities`). A missing ConfigMap is an empty record. Writes
// read the ConfigMap, change one entry, drop the records at least
// RecordMaxAge old, and update it with the resourceVersion read, retrying on
// a conflict. A write the ConfigMap's size limit refuses returns an error,
// and writes are then skipped (Record returns nil) until recordRefresh later,
// while reads go on serving what is stored.
type ConfigMapRecorder struct {
	c         client.Client
	namespace string
	name      string
	now       func() time.Time
	logger    *slog.Logger

	// writeSem is a one-slot semaphore held around each read, change and
	// update, so this process's writes never conflict with each other. A
	// write waiting for it gives up when its context ends.
	writeSem chan struct{}

	mu sync.Mutex
	// known holds, per subject, the record as this recorder last read or
	// wrote it, so a token that confirms a fresh record costs no API call.
	known map[string]Seen
	// fullUntil is when writes may be tried again after one was refused
	// because the ConfigMap is full; zero when none was. Guarded by mu.
	fullUntil time.Time

	// snapMu is held while the snapshot is read or replaced, so lookups that
	// miss it together share one API read.
	snapMu sync.Mutex
	// snap is the last good read of the identities ConfigMap for Lookup and
	// ByUsername; nil until one succeeds. Its records are never changed.
	snap map[string]Seen
	// nextRead is when the next lookup reads the ConfigMap again: SnapshotTTL
	// after the last read, good or failed; zero after a write.
	nextRead time.Time
}

var _ Recorder = (*ConfigMapRecorder)(nil)

// NewConfigMapRecorder returns a ConfigMapRecorder for the ConfigMap
// namespace/name. now is the clock (time.Now when nil).
func NewConfigMapRecorder(c client.Client, namespace, name string, now func() time.Time) *ConfigMapRecorder {
	if now == nil {
		now = time.Now
	}
	return &ConfigMapRecorder{c: c, namespace: namespace, name: name, now: now, logger: slog.Default(), known: map[string]Seen{}, writeSem: make(chan struct{}, 1)}
}

// Record implements Recorder.
func (r *ConfigMapRecorder) Record(ctx context.Context, s Seen) error {
	if s.Subject == "" {
		return errors.New("identity record: no subject")
	}
	groups := s.Groups
	if groups == nil {
		groups = []string{}
	}
	now := r.now()

	r.mu.Lock()
	k, ok := r.known[s.Subject]
	full := now.Before(r.fullUntil)
	r.mu.Unlock()
	if (ok && current(k, s.Username, groups, now)) || full {
		return nil
	}

	select {
	case r.writeSem <- struct{}{}:
	case <-ctx.Done():
		return fmt.Errorf("identity record: waiting to write %s/%s: %w", r.namespace, r.name, ctx.Err())
	}
	defer func() { <-r.writeSem }()
	r.mu.Lock()
	full = now.Before(r.fullUntil) // set by the write this one waited for
	r.mu.Unlock()
	if full {
		return nil
	}
	var result Seen
	err := retry.OnError(retry.DefaultRetry, retriable, func() error {
		cm, records, err := r.read(ctx)
		if err != nil {
			return err
		}
		if old, ok := records[s.Subject]; ok && current(old, s.Username, groups, now) {
			result = old
			return nil
		}
		for sub, old := range records {
			if now.Sub(old.RecordedAt) >= RecordMaxAge {
				delete(records, sub)
			}
		}
		result = Seen{Subject: s.Subject, Username: s.Username, Groups: groups, RecordedAt: now}
		records[s.Subject] = result
		data, err := json.Marshal(records)
		if err != nil {
			return fmt.Errorf("identity record: encoding %s: %w", IdentitiesKey, err)
		}
		create := cm == nil
		if create {
			cm = &corev1.ConfigMap{ObjectMeta: metav1.ObjectMeta{Name: r.name, Namespace: r.namespace}}
		}
		if cm.Data == nil {
			cm.Data = map[string]string{}
		}
		cm.Data[IdentitiesKey] = string(data)
		if dataSize(cm) > corev1.MaxSecretSize {
			return errFull
		}
		if create {
			return r.c.Create(ctx, cm)
		}
		return r.c.Update(ctx, cm)
	})
	if errors.Is(err, errFull) || tooLarge(err) {
		until := now.Add(recordRefresh)
		r.mu.Lock()
		r.fullUntil = until
		r.mu.Unlock()
		return fmt.Errorf("identity record: %s/%s is full; no writes until %s: %w", r.namespace, r.name, until.UTC().Format(time.RFC3339), err)
	}
	if err != nil {
		return fmt.Errorf("identity record: writing %s/%s: %w", r.namespace, r.name, err)
	}
	r.mu.Lock()
	r.known[s.Subject] = result
	r.mu.Unlock()
	// The snapshot may predate the write: expire it, so this replica's next
	// lookup reads what was just written.
	r.snapMu.Lock()
	r.nextRead = time.Time{}
	r.snapMu.Unlock()
	return nil
}

// Lookup implements Recorder.
func (r *ConfigMapRecorder) Lookup(ctx context.Context, subject string) (Seen, bool, error) {
	records, err := r.snapshot(ctx)
	if err != nil {
		return Seen{}, false, err
	}
	s, ok := records[subject]
	s.Groups = slices.Clone(s.Groups)
	return s, ok, nil
}

// ByUsername implements Recorder.
func (r *ConfigMapRecorder) ByUsername(ctx context.Context, username string) (Seen, int, error) {
	if username == "" {
		return Seen{}, 0, nil
	}
	records, err := r.snapshot(ctx)
	if err != nil {
		return Seen{}, 0, err
	}
	var best Seen
	n := 0
	for _, s := range records {
		if s.Username != username {
			continue
		}
		if n == 0 || s.RecordedAt.After(best.RecordedAt) || (s.RecordedAt.Equal(best.RecordedAt) && s.Subject < best.Subject) {
			best = s
		}
		n++
	}
	best.Groups = slices.Clone(best.Groups)
	return best, n, nil
}

// snapshot returns the records of the last good read of the ConfigMap,
// reading it again when SnapshotTTL has passed since the last read or a
// write expired it. When that read fails and there was a good read before,
// it logs a warning and serves the older records (each carries its own
// recordedAt), trying again after SnapshotTTL; only with no good read ever
// does it return the error, and then the next call reads again. The map
// returned is shared and must not be changed.
func (r *ConfigMapRecorder) snapshot(ctx context.Context) (map[string]Seen, error) {
	r.snapMu.Lock()
	defer r.snapMu.Unlock()
	now := r.now()
	if r.snap != nil && now.Before(r.nextRead) {
		return r.snap, nil
	}
	_, records, err := r.read(ctx)
	if err != nil {
		if r.snap == nil {
			return nil, err
		}
		r.logger.Warn("reading identity records failed; serving the last good read", "error", err)
		r.nextRead = now.Add(SnapshotTTL)
		return r.snap, nil
	}
	r.snap, r.nextRead = records, now.Add(SnapshotTTL)
	return records, nil
}

// read gets the ConfigMap and decodes its records, each with its Subject
// filled from its key. A missing ConfigMap is (nil, empty map, nil).
func (r *ConfigMapRecorder) read(ctx context.Context) (*corev1.ConfigMap, map[string]Seen, error) {
	var cm corev1.ConfigMap
	err := r.c.Get(ctx, client.ObjectKey{Namespace: r.namespace, Name: r.name}, &cm)
	if apierrors.IsNotFound(err) {
		return nil, map[string]Seen{}, nil
	}
	if err != nil {
		return nil, nil, fmt.Errorf("identity record: reading %s/%s: %w", r.namespace, r.name, err)
	}
	records := map[string]Seen{}
	if raw := cm.Data[IdentitiesKey]; raw != "" {
		if err := json.Unmarshal([]byte(raw), &records); err != nil {
			return nil, nil, fmt.Errorf("identity record: decoding %s in %s/%s: %w", IdentitiesKey, r.namespace, r.name, err)
		}
	}
	for sub, s := range records {
		s.Subject = sub
		records[sub] = s
	}
	return &cm, records, nil
}

// current reports whether stored already says username and groups (in any
// order) and was confirmed no more than a day before now.
func current(stored Seen, username string, groups []string, now time.Time) bool {
	return stored.Username == username && sameGroups(stored.Groups, groups) && now.Sub(stored.RecordedAt) <= recordRefresh
}

func sameGroups(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	a, b = slices.Clone(a), slices.Clone(b)
	slices.Sort(a)
	slices.Sort(b)
	return slices.Equal(a, b)
}

// errFull is a write that would take the ConfigMap's data past the API
// server's limit, so it is not sent.
var errFull = errors.New("the data would exceed the ConfigMap size limit")

// dataSize is what the API server counts against a ConfigMap's size limit
// (corev1.MaxSecretSize, 1 MiB): the lengths of its data and binary data
// values.
func dataSize(cm *corev1.ConfigMap) int {
	n := 0
	for _, v := range cm.Data {
		n += len(v)
	}
	for _, v := range cm.BinaryData {
		n += len(v)
	}
	return n
}

// tooLarge is an update the API server refused for its size: a ConfigMap
// whose data is over the limit (422, a FieldValueTooLong cause) or a
// request body over the server's limit (413).
func tooLarge(err error) bool {
	return apierrors.IsRequestEntityTooLargeError(err) ||
		(apierrors.IsInvalid(err) && apierrors.HasStatusCause(err, metav1.CauseTypeTooLong))
}

// retriable is a write lost to another writer: an update with a stale
// resourceVersion, or a create that another writer beat.
func retriable(err error) bool {
	return apierrors.IsConflict(err) || apierrors.IsAlreadyExists(err)
}
