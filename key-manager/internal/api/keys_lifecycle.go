package api

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"slices"
	"strings"
	"time"

	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/identity"
	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/lastused"
	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/secrets"
)

// LastUsedReader says when each key was last used; *lastused.Reader is one.
type LastUsedReader interface {
	Get(ctx context.Context) (*lastused.Snapshot, error)
}

// OwnerRecords finds when a person was last seen signed in;
// identity.Recorder is one.
type OwnerRecords interface {
	Lookup(ctx context.Context, subject string) (identity.Seen, bool, error)
	ByUsername(ctx context.Context, username string) (identity.Seen, int, error)
}

// WithLastUsed makes the key lists carry each key's last use, read from r.
// Without it they say last use is not tracked. It returns h.
func (h *Handler) WithLastUsed(r LastUsedReader) *Handler {
	h.lastUsed = r
	return h
}

// WithOwnerRecords makes GET /api/admin/keys say when each key's owner was
// last seen signed in. It returns h.
func (h *Handler) WithOwnerRecords(r OwnerRecords) *Handler {
	h.owners = r
	return h
}

// keyView is a key as the key lists send it: its metadata and its last use.
type keyView struct {
	secrets.KeyInfo
	// LastUsedAt is the start of the hour (last 48 hours) or UTC day of the
	// key's last request; nil when it has none since lastUsed.since, or last
	// use is not tracked or could not be read.
	LastUsedAt *time.Time `json:"lastUsedAt"`
}

// lastUsedStatus is the key lists' `lastUsed`: nil when last use is not
// tracked (usage tracking off).
type lastUsedStatus struct {
	// Available is false when OpenMeter could not be read just now; every
	// lastUsedAt is then null and means unknown, not unused.
	Available bool `json:"available"`
	// Since is how far back last use was looked for. A key with a null
	// lastUsedAt was not used since; zero when not available.
	Since *time.Time `json:"since"`
}

// withLastUse pairs keys with their last use. A failed read is logged and
// answered as unavailable, so the key list still works.
func (h *Handler) withLastUse(ctx context.Context, keys []secrets.KeyInfo) ([]keyView, *lastUsedStatus) {
	out := make([]keyView, len(keys))
	for i, k := range keys {
		out[i].KeyInfo = k
	}
	if h.lastUsed == nil {
		return out, nil
	}
	snap, err := h.lastUsed.Get(ctx)
	if err != nil {
		h.logger.Warn("reading keys' last use from OpenMeter failed; answering it as unknown", "error", err)
		return out, &lastUsedStatus{}
	}
	for i := range out {
		if at, ok := snap.At[out[i].ClientID]; ok {
			at := at
			out[i].LastUsedAt = &at
		}
	}
	since := snap.Since
	return out, &lastUsedStatus{Available: true, Since: &since}
}

// renameKeyRequest is the body of PATCH /api/keys/{namespace}/{model}/{clientID}.
type renameKeyRequest struct {
	Description *string `json:"description"`
}

// renameKey handles PATCH /api/keys/{namespace}/{model}/{clientID}: the
// key's owner changes its description. The key itself is not touched.
func (h *Handler) renameKey(w http.ResponseWriter, r *http.Request) {
	user, ok := UserFromContext(r.Context())
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	var req renameKeyRequest
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 4096)).Decode(&req); err != nil || req.Description == nil {
		http.Error(w, "bad request: want {\"description\": \"...\"}", http.StatusBadRequest)
		return
	}
	description := strings.TrimSpace(*req.Description)
	if len(description) > secrets.MaxDescriptionLength {
		http.Error(w, "bad request: description is longer than 200 bytes", http.StatusBadRequest)
		return
	}
	found, status := h.ownKey(r, user)
	if found == nil {
		http.Error(w, http.StatusText(status), status)
		return
	}
	info, err := h.secrets.RenameKey(r.Context(), found.ModelName, found.ClientID, description)
	if errors.Is(err, secrets.ErrKeyNotFound) {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if err != nil {
		h.logger.Error("renameKey failed", "error", err, "user", user.Username, "model", found.ModelName, "clientID", found.ClientID)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	views, _ := h.withLastUse(r.Context(), []secrets.KeyInfo{info})
	writeJSON(w, http.StatusOK, views[0])
}

// ownKey finds the live key the path names, when it is user's. Otherwise it
// returns nil and the status to answer: 404 for no such key, 403 for
// another person's, 500 when the keys can't be read.
func (h *Handler) ownKey(r *http.Request, user *UserInfo) (*secrets.KeyInfo, int) {
	namespace, model, clientID := r.PathValue("namespace"), r.PathValue("model"), r.PathValue("clientID")
	keys, err := h.secrets.ListKeys(r.Context(), model)
	if err != nil {
		h.logger.Error("listing a model's keys failed", "error", err, "user", user.Username, "model", model)
		return nil, http.StatusInternalServerError
	}
	for i := range keys {
		if keys[i].ClientID == clientID && keys[i].Namespace == namespace {
			if keys[i].Creator != user.Username {
				return nil, http.StatusForbidden
			}
			return &keys[i], 0
		}
	}
	return nil, http.StatusNotFound
}

// adminKey is one key in GET /api/admin/keys.
type adminKey struct {
	keyView
	// OwnerSeenAt is when a token of the key's owner last confirmed their
	// record (refreshed at most daily), or nil when they have not been seen
	// in identity.RecordMaxAge, or owner records are not kept.
	OwnerSeenAt *time.Time `json:"ownerSeenAt"`
}

// ownerSeenStatus is GET /api/admin/keys' `ownerSeen`: nil when owner
// records are not kept (LLM_IDENTITIES_CONFIGMAP unset).
type ownerSeenStatus struct {
	// Available is false when the records could not be read just now.
	Available bool `json:"available"`
	// MaxAgeDays is how long a person is remembered unseen: a null
	// ownerSeenAt means not seen for at least this long.
	MaxAgeDays int `json:"maxAgeDays"`
}

// getAdminKeys handles GET /api/admin/keys: every live key, whoever owns it,
// with its last use and when its owner was last seen signed in. Sorted by
// owner, then newest key first.
func (h *Handler) getAdminKeys(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	keys, err := h.secrets.ListAllKeys(ctx)
	if err != nil {
		h.logger.Error("getAdminKeys: listing keys failed", "error", err)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	views, lu := h.withLastUse(ctx, keys)
	out := make([]adminKey, len(views))
	var seen *ownerSeenStatus
	if h.owners != nil {
		seen = &ownerSeenStatus{Available: true, MaxAgeDays: int(identity.RecordMaxAge / (24 * time.Hour))}
	}
	for i, v := range views {
		out[i].keyView = v
		if seen == nil || !seen.Available {
			continue
		}
		at, err := h.ownerSeen(ctx, v.KeyInfo)
		if err != nil {
			h.logger.Warn("reading owner records failed; answering owners' last sign-in as unknown", "error", err)
			seen.Available = false
			for j := range out {
				out[j].OwnerSeenAt = nil
			}
			continue
		}
		out[i].OwnerSeenAt = at
	}
	slices.SortFunc(out, func(a, b adminKey) int {
		return cmp.Or(cmp.Compare(a.Creator, b.Creator), b.CreatedAt.Compare(a.CreatedAt), cmp.Compare(a.ClientID, b.ClientID))
	})
	writeJSON(w, http.StatusOK, map[string]any{"keys": out, "lastUsed": lu, "ownerSeen": seen})
}

// ownerSeen is when k's owner was last seen: by the key's subject, else, for
// a key minted before subjects were stored, by the creator's username.
func (h *Handler) ownerSeen(ctx context.Context, k secrets.KeyInfo) (*time.Time, error) {
	var (
		s     identity.Seen
		found bool
		err   error
	)
	if sub := cmp.Or(k.CreatorSubject, k.InferredSubject); sub != "" {
		s, found, err = h.owners.Lookup(ctx, sub)
	} else {
		var n int
		s, n, err = h.owners.ByUsername(ctx, k.Creator)
		found = n > 0
	}
	if err != nil || !found {
		return nil, err
	}
	at := s.RecordedAt
	return &at, nil
}

// adminRevokeKey handles DELETE /api/admin/keys/{namespace}/{model}/{clientID}:
// an admin revokes anyone's key, as its owner would.
func (h *Handler) adminRevokeKey(w http.ResponseWriter, r *http.Request) {
	user, _ := UserFromContext(r.Context())
	namespace, model, clientID := r.PathValue("namespace"), r.PathValue("model"), r.PathValue("clientID")
	keys, err := h.secrets.ListKeys(r.Context(), model)
	if err != nil {
		h.logger.Error("adminRevokeKey: listing keys failed", "error", err, "model", model)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	i := slices.IndexFunc(keys, func(k secrets.KeyInfo) bool { return k.ClientID == clientID && k.Namespace == namespace })
	if i < 0 {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	err = h.secrets.RevokeKey(r.Context(), model, clientID)
	if errors.Is(err, secrets.ErrKeyNotFound) {
		// Revoked by someone else, or expired, since it was listed.
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	if err != nil {
		h.logger.Error("adminRevokeKey failed", "error", err, "model", model, "clientID", clientID)
		http.Error(w, "internal server error", http.StatusInternalServerError)
		return
	}
	h.logger.Info("an admin revoked a key", "admin", user.Username, "owner", keys[i].Creator, "model", model, "clientID", clientID)
	w.WriteHeader(http.StatusNoContent)
}
