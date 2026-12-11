// Package identity answers "who owns this API key?" for the usage pipeline.
//
// The gateway's usage records name an API key only by its client ID. Usage is
// billed to people and teams, so the pipeline looks the client ID up here and
// gets back the creator's OIDC subject, username and groups as recorded when
// the key was minted, and the groups the key manager last saw the creator's
// token carry (contract P13).
//
// The lookup is served on its own internal listener, never through the public
// key API: it answers for any key without authentication.
package identity

import (
	"context"
	"encoding/json"
	"log/slog"
	"net/http"
	"sync"
	"time"

	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/secrets"
)

// Owner is the person who minted an API key.
type Owner struct {
	ClientID string `json:"clientId"`
	Subject  string `json:"subject"`
	Username string `json:"username"`
	// Groups are the creator's groups when the key was minted.
	Groups []string `json:"groups"`
	// CurrentGroups are the groups the creator's token carried when the key
	// manager last saw one (P17); GroupsRecorded is false, and neither field
	// is set, when it never has.
	CurrentGroups    []string   `json:"currentGroups,omitempty"`
	GroupsRecorded   bool       `json:"groupsRecorded"`
	GroupsRecordedAt *time.Time `json:"groupsRecordedAt,omitempty"`

	modelName string // the key's model, to find it for a backfill; never sent
}

// KeyLister lists the metadata of every API key, and the owners of recently
// revoked ones, and stores the inferred subject of a key that has no subject
// (secrets.Manager).
type KeyLister interface {
	ListAllKeysIncludingRevoked(ctx context.Context) ([]secrets.KeyInfo, error)
	BackfillInferredSubject(ctx context.Context, modelName, clientID, subject string) (string, error)
}

// minRefreshInterval is the least time between two reads of the key store.
// Each read lists every key from the Kubernetes API, and an unknown client ID
// is what triggers one.
const minRefreshInterval = time.Second

// backfillTimeout bounds one write of a key's inferred subject. The write
// runs apart from the lookup, which never waits for it.
const backfillTimeout = 10 * time.Second

// backfillRetry is how long after a failed backfill the next lookup of the
// key may try again. Until then the key is answered from the record.
const backfillRetry = 5 * time.Minute

// Handler serves the key-owner lookup.
type Handler struct {
	keys  KeyLister
	names Recorder // nil: no identity record, owners answered as minted

	mu     sync.RWMutex
	owners map[string]Owner // every key seen in the key store, revoked or not

	refreshMu   sync.Mutex // held while reading the key store
	lastRefresh time.Time  // when the last read started
	minInterval time.Duration

	logger *slog.Logger

	backfillMu sync.Mutex
	// backfillNext holds, per client ID, when a backfill of its inferred
	// subject may next start: the far future while one runs, backfillRetry
	// after one failed.
	backfillNext map[string]time.Time
	backfills    sync.WaitGroup // running backfills, for tests
}

// NewHandler returns a Handler over keys that answers owners' current groups
// from names. With names nil it answers owners as they were when their keys
// were minted.
func NewHandler(keys KeyLister, names Recorder) *Handler {
	return &Handler{keys: keys, names: names, owners: map[string]Owner{}, minInterval: minRefreshInterval,
		logger: slog.Default(), backfillNext: map[string]time.Time{}}
}

// RegisterRoutes registers GET /internal/v1/key-owners/{clientID}.
func (h *Handler) RegisterRoutes(mux *http.ServeMux) {
	mux.HandleFunc("GET /internal/v1/key-owners/{clientID}", h.getOwner)
}

// owner returns the owner of a key.
//
// A client ID is never reissued, so its owner never changes: owners are
// remembered for good, including after the key is revoked, since the access
// log for a key's last requests can arrive after that. A revoked key's owner
// is also kept in the key store (secrets.RevokedKeyRetention), so it is
// still found after the key manager restarts. An unknown client ID
// (usually a key minted since the last read) triggers a fresh read of the key
// store. Reads are at least minInterval apart, and lookups that arrive while
// one is in progress share it, so unknown IDs cannot make the key manager
// list every key from the Kubernetes API once each.
func (h *Handler) owner(ctx context.Context, clientID string) (Owner, bool, error) {
	if o, ok := h.cached(clientID); ok {
		return o, true, nil
	}
	arrived := time.Now()
	h.refreshMu.Lock()
	defer h.refreshMu.Unlock()
	if h.lastRefresh.After(arrived) {
		// The key store was read after this lookup arrived.
		o, ok := h.cached(clientID)
		return o, ok, nil
	}
	if wait := time.Until(h.lastRefresh.Add(h.minInterval)); wait > 0 {
		select {
		case <-ctx.Done():
			return Owner{}, false, ctx.Err()
		case <-time.After(wait):
		}
	}
	// When the read starts, not when it ends: a key minted during the read
	// may be missing from it, so a lookup that arrived meanwhile reads again.
	h.lastRefresh = time.Now()
	keys, err := h.keys.ListAllKeysIncludingRevoked(ctx)
	if err != nil {
		return Owner{}, false, err
	}
	h.mu.Lock()
	for _, k := range keys {
		subject := k.CreatorSubject
		if subject == "" {
			subject = k.InferredSubject
		}
		o := Owner{ClientID: k.ClientID, Subject: subject, Username: k.Creator, Groups: k.CreatorGroups, modelName: k.ModelName}
		if prev, ok := h.owners[k.ClientID]; ok && o.Subject == "" {
			// A read that started before a backfill was written: a key's
			// subject, once known, is never taken away.
			o.Subject = prev.Subject
		}
		h.owners[k.ClientID] = o
	}
	h.mu.Unlock()
	o, ok := h.cached(clientID)
	return o, ok, nil
}

func (h *Handler) cached(clientID string) (Owner, bool) {
	h.mu.RLock()
	defer h.mu.RUnlock()
	o, ok := h.owners[clientID]
	return o, ok
}

// withRecord adds to o what the identity record holds for its creator: their
// current groups and username, and, for a key minted before creator subjects
// were stored and with no inferred subject yet, the subject of the person its
// creator's username names (Q59).
// The record changes as people come and go, so it is read for every lookup
// and never kept in h.owners.
func (h *Handler) withRecord(ctx context.Context, o Owner) (Owner, error) {
	if h.names == nil {
		return o, nil
	}
	var (
		s   Seen
		ok  bool
		err error
	)
	if o.Subject != "" {
		s, ok, err = h.names.Lookup(ctx, o.Subject)
	} else {
		var n int
		s, n, err = h.names.ByUsername(ctx, o.Username)
		ok = n > 0
		if ok {
			o.Subject = s.Subject
		}
		if n == 1 {
			// Only an unambiguous name: when several subjects carry it, the
			// newest answers, but none is stored for good.
			h.backfill(o)
		}
	}
	if err != nil || !ok {
		return o, err
	}
	if s.Username != "" {
		o.Username = s.Username
	}
	o.CurrentGroups = s.Groups
	o.GroupsRecorded = true
	recordedAt := s.RecordedAt
	o.GroupsRecordedAt = &recordedAt
	return o, nil
}

// backfill stores o.Subject, found in the identity record by o's username,
// on o's key as its inferred subject (secrets.KeyInfo.InferredSubject, never
// CreatorSubject, which the OpenMeter customer sync keys on), so the key
// keeps its owner after the record drops them (the record keeps people seen
// in the last RecordMaxAge). It runs apart from the lookup, which answers
// from the record meanwhile; at most one runs per key, and after a failure
// (logged at Warn) the key is not tried again for backfillRetry. A success also fills the remembered owner, so later lookups
// use the stored subject.
func (h *Handler) backfill(o Owner) {
	if o.Subject == "" || o.modelName == "" {
		return
	}
	now := time.Now()
	h.backfillMu.Lock()
	if next, ok := h.backfillNext[o.ClientID]; ok && now.Before(next) {
		h.backfillMu.Unlock()
		return
	}
	h.backfillNext[o.ClientID] = now.Add(100 * 365 * 24 * time.Hour) // running
	h.backfillMu.Unlock()

	h.backfills.Add(1)
	go func() {
		defer h.backfills.Done()
		ctx, cancel := context.WithTimeout(context.Background(), backfillTimeout)
		defer cancel()
		stored, err := h.keys.BackfillInferredSubject(ctx, o.modelName, o.ClientID, o.Subject)
		if err != nil {
			h.backfillMu.Lock()
			h.backfillNext[o.ClientID] = time.Now().Add(backfillRetry)
			h.backfillMu.Unlock()
			h.logger.Warn("storing a key's inferred subject failed; answering its owner from the identity record", "clientId", o.ClientID, "error", err)
			return
		}
		// Fill the remembered owner before opening the gate, so a lookup let
		// through by it already sees the stored subject.
		h.mu.Lock()
		if cur, ok := h.owners[o.ClientID]; ok && cur.Subject == "" {
			cur.Subject = stored
			h.owners[o.ClientID] = cur
		}
		h.mu.Unlock()
		h.backfillMu.Lock()
		delete(h.backfillNext, o.ClientID)
		h.backfillMu.Unlock()
	}()
}

// waitBackfills waits for the backfills running now.
func (h *Handler) waitBackfills() { h.backfills.Wait() }

func (h *Handler) getOwner(w http.ResponseWriter, r *http.Request) {
	o, ok, err := h.owner(r.Context(), r.PathValue("clientID"))
	if err == nil && ok {
		o, err = h.withRecord(r.Context(), o)
		if err != nil {
			http.Error(w, "reading identity records", http.StatusServiceUnavailable)
			return
		}
	}
	switch {
	case err != nil:
		http.Error(w, "reading API keys", http.StatusServiceUnavailable)
	case !ok:
		http.Error(w, "unknown API key", http.StatusNotFound)
	default:
		if o.Groups == nil {
			o.Groups = []string{}
		}
		w.Header().Set("Content-Type", "application/json")
		_ = json.NewEncoder(w).Encode(o)
	}
}
