package api

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/identity"
	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/lastused"
	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/models"
	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/secrets"
	"github.com/nebari-dev/llm-serving-pack/shared/oidc"
)

var (
	since   = time.Date(2026, 9, 15, 0, 0, 0, 0, time.UTC)
	usedAt  = time.Date(2026, 12, 14, 13, 0, 0, 0, time.UTC)
	seenAda = time.Date(2026, 12, 13, 9, 0, 0, 0, time.UTC)
)

type fakeLastUsed struct {
	snap *lastused.Snapshot
	err  error
}

func (f fakeLastUsed) Get(context.Context) (*lastused.Snapshot, error) { return f.snap, f.err }

type fakeOwners struct {
	bySubject map[string]identity.Seen
	err       error
}

func (f fakeOwners) Lookup(_ context.Context, sub string) (identity.Seen, bool, error) {
	s, ok := f.bySubject[sub]
	return s, ok, f.err
}

func (f fakeOwners) ByUsername(_ context.Context, name string) (identity.Seen, int, error) {
	for _, s := range f.bySubject {
		if s.Username == name {
			return s, 1, f.err
		}
	}
	return identity.Seen{}, 0, f.err
}

func lifecycleKeys() []secrets.KeyInfo {
	return []secrets.KeyInfo{
		{ClientID: "k-ada", Creator: "ada", CreatorSubject: "sub-ada", Description: "notebook", ModelName: "m", Namespace: "ns", CreatedAt: time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)},
		{ClientID: "k-bob", Creator: "bob", CreatorSubject: "sub-bob", Description: "bot", ModelName: "m", Namespace: "ns", CreatedAt: time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)},
		// Minted before subjects were stored: its owner is found by username.
		{ClientID: "k-ada-old", Creator: "ada", ModelName: "m", Namespace: "ns", CreatedAt: time.Date(2026, 1, 1, 0, 0, 0, 0, time.UTC)},
	}
}

var ada = &UserInfo{Username: "ada", Subject: "sub-ada"}

func TestKeysCarryTheirLastUse(t *testing.T) {
	h := newHandlerWithMocks(&mockModelLister{}, &mockKeyManager{keys: lifecycleKeys()[:1]}).
		WithLastUsed(fakeLastUsed{snap: &lastused.Snapshot{Since: since, At: map[string]time.Time{"k-ada": usedAt}}})
	rec := callHandler(t, h, "GET", "/api/keys", nil, ada)
	var resp struct {
		Keys     []map[string]any `json:"keys"`
		LastUsed map[string]any   `json:"lastUsed"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil {
		t.Fatal(err)
	}
	if resp.Keys[0]["lastUsedAt"] != usedAt.Format(time.RFC3339) || resp.Keys[0]["clientId"] != "k-ada" || resp.Keys[0]["description"] != "notebook" {
		t.Fatalf("key %v", resp.Keys[0])
	}
	if resp.LastUsed["available"] != true || resp.LastUsed["since"] != since.Format(time.RFC3339) {
		t.Fatalf("lastUsed %v", resp.LastUsed)
	}
}

func TestKeysWithoutLastUseTracking(t *testing.T) {
	h := newHandlerWithMocks(&mockModelLister{}, &mockKeyManager{keys: lifecycleKeys()[:1]})
	rec := callHandler(t, h, "GET", "/api/keys", nil, ada)
	if !strings.Contains(rec.Body.String(), `"lastUsed":null`) || !strings.Contains(rec.Body.String(), `"lastUsedAt":null`) {
		t.Fatalf("body %s", rec.Body)
	}
}

// OpenMeter being down never breaks the key list: last use reads as unknown.
func TestKeysWhenLastUseCannotBeRead(t *testing.T) {
	h := newHandlerWithMocks(&mockModelLister{}, &mockKeyManager{keys: lifecycleKeys()[:1]}).
		WithLastUsed(fakeLastUsed{err: errors.New("openmeter down")})
	rec := callHandler(t, h, "GET", "/api/keys", nil, ada)
	if rec.Code != http.StatusOK || !strings.Contains(rec.Body.String(), `"lastUsed":{"available":false,"since":null}`) {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
}

func TestRenameOwnKey(t *testing.T) {
	km := &mockKeyManager{keys: lifecycleKeys()}
	h := newHandlerWithMocks(&mockModelLister{}, km)
	rec := callHandler(t, h, "PATCH", "/api/keys/ns/m/k-ada", map[string]string{"description": "  Research notebook  "}, ada)
	if rec.Code != http.StatusOK || len(km.renamed) != 1 || km.renamed[0] != "k-ada=Research notebook" {
		t.Fatalf("%d %s, renamed %v", rec.Code, rec.Body, km.renamed)
	}
	var got map[string]any
	_ = json.Unmarshal(rec.Body.Bytes(), &got)
	if got["description"] != "Research notebook" || got["clientId"] != "k-ada" {
		t.Fatalf("answer %v", got)
	}
}

func TestRenameRefusals(t *testing.T) {
	cases := []struct {
		name string
		path string
		body any
		want int
	}{
		{"another person's key", "/api/keys/ns/m/k-bob", map[string]string{"description": "x"}, http.StatusForbidden},
		{"no such key", "/api/keys/ns/m/k-none", map[string]string{"description": "x"}, http.StatusNotFound},
		{"wrong namespace", "/api/keys/other/m/k-ada", map[string]string{"description": "x"}, http.StatusNotFound},
		{"no description", "/api/keys/ns/m/k-ada", map[string]string{}, http.StatusBadRequest},
		{"too long", "/api/keys/ns/m/k-ada", map[string]string{"description": strings.Repeat("x", secrets.MaxDescriptionLength+1)}, http.StatusBadRequest},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			km := &mockKeyManager{keys: lifecycleKeys()}
			rec := callHandler(t, newHandlerWithMocks(&mockModelLister{}, km), "PATCH", c.path, c.body, ada)
			if rec.Code != c.want || len(km.renamed) != 0 {
				t.Fatalf("%d %s, renamed %v; want %d and no rename", rec.Code, rec.Body, km.renamed, c.want)
			}
		})
	}
}

func adminHandler(km *mockKeyManager) *Handler {
	return newHandlerWithMocks(&mockModelLister{}, km).WithAdminGroups([]string{"/admins"}, oidc.GroupFormPath)
}

var admin = &UserInfo{Username: "root", Groups: []string{"/admins"}}

func TestAdminKeysListEveryKeyWithItsOwnersLastSignIn(t *testing.T) {
	h := adminHandler(&mockKeyManager{keys: lifecycleKeys()}).
		WithLastUsed(fakeLastUsed{snap: &lastused.Snapshot{Since: since, At: map[string]time.Time{"k-bob": usedAt}}}).
		WithOwnerRecords(fakeOwners{bySubject: map[string]identity.Seen{"sub-ada": {Subject: "sub-ada", Username: "ada", RecordedAt: seenAda}}})
	rec := callHandler(t, h, "GET", "/api/admin/keys", nil, admin)
	var resp struct {
		Keys []struct {
			ClientID    string     `json:"clientId"`
			Creator     string     `json:"creator"`
			LastUsedAt  *time.Time `json:"lastUsedAt"`
			OwnerSeenAt *time.Time `json:"ownerSeenAt"`
		} `json:"keys"`
		LastUsed  map[string]any `json:"lastUsed"`
		OwnerSeen map[string]any `json:"ownerSeen"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &resp); err != nil || rec.Code != http.StatusOK {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if len(resp.Keys) != 3 {
		t.Fatalf("keys %+v", resp.Keys)
	}
	// By owner, newest key first.
	a, aOld, b := resp.Keys[0], resp.Keys[1], resp.Keys[2]
	if a.ClientID != "k-ada" || aOld.ClientID != "k-ada-old" || b.ClientID != "k-bob" {
		t.Fatalf("order %s %s %s", a.ClientID, aOld.ClientID, b.ClientID)
	}
	if a.OwnerSeenAt == nil || !a.OwnerSeenAt.Equal(seenAda) || aOld.OwnerSeenAt == nil || !aOld.OwnerSeenAt.Equal(seenAda) {
		t.Fatalf("ada's keys' owner seen %v, %v", a.OwnerSeenAt, aOld.OwnerSeenAt)
	}
	if b.OwnerSeenAt != nil || b.LastUsedAt == nil || !b.LastUsedAt.Equal(usedAt) {
		t.Fatalf("bob's key %+v", b)
	}
	if resp.OwnerSeen["available"] != true || resp.OwnerSeen["maxAgeDays"] != float64(7) {
		t.Fatalf("ownerSeen %v", resp.OwnerSeen)
	}
}

func TestAdminKeysWhenOwnerRecordsCannotBeRead(t *testing.T) {
	h := adminHandler(&mockKeyManager{keys: lifecycleKeys()}).
		WithOwnerRecords(fakeOwners{err: errors.New("api server down")})
	rec := callHandler(t, h, "GET", "/api/admin/keys", nil, admin)
	body := rec.Body.String()
	if rec.Code != http.StatusOK || !strings.Contains(body, `"ownerSeen":{"available":false,"maxAgeDays":7}`) || strings.Contains(body, `"ownerSeenAt":"`) {
		t.Fatalf("%d %s", rec.Code, body)
	}
}

func TestAdminKeyRoutesNeedAnAdmin(t *testing.T) {
	km := &mockKeyManager{keys: lifecycleKeys()}
	h := adminHandler(km)
	for _, c := range []struct{ method, path string }{
		{"GET", "/api/admin/keys"},
		{"DELETE", "/api/admin/keys/ns/m/k-bob"},
	} {
		if rec := callHandler(t, h, c.method, c.path, nil, ada); rec.Code != http.StatusForbidden {
			t.Fatalf("%s %s by a non-admin: %d", c.method, c.path, rec.Code)
		}
	}
}

func TestAdminRevokesAnyonesKey(t *testing.T) {
	h := adminHandler(&mockKeyManager{keys: lifecycleKeys()})
	if rec := callHandler(t, h, "DELETE", "/api/admin/keys/ns/m/k-bob", nil, admin); rec.Code != http.StatusNoContent {
		t.Fatalf("%d %s", rec.Code, rec.Body)
	}
	if rec := callHandler(t, h, "DELETE", "/api/admin/keys/ns/m/k-none", nil, admin); rec.Code != http.StatusNotFound {
		t.Fatalf("unknown key: %d", rec.Code)
	}
	// Revoked by someone else between the list and the revoke.
	h = adminHandler(&mockKeyManager{keys: lifecycleKeys(), revokeErr: fmt.Errorf("key k-bob: %w", secrets.ErrKeyNotFound)})
	if rec := callHandler(t, h, "DELETE", "/api/admin/keys/ns/m/k-bob", nil, admin); rec.Code != http.StatusNotFound {
		t.Fatalf("a key already revoked: %d", rec.Code)
	}
}

func TestCreateKeyWithExpiry(t *testing.T) {
	lister := &mockModelLister{models: []models.ModelInfo{{Name: "m"}}}
	at := time.Now().Add(30 * 24 * time.Hour).UTC().Truncate(time.Second)
	km := &mockKeyManager{createResult: &secrets.CreateKeyResult{ClientID: "c", APIKey: "k"}}
	rec := callHandler(t, newHandlerWithMocks(lister, km), "POST", "/api/keys", map[string]any{"modelName": "m", "expiresAt": at.Format(time.RFC3339)}, ada)
	if rec.Code != http.StatusCreated || km.createdUntil == nil || !km.createdUntil.Equal(at) {
		t.Fatalf("%d %s, expiry %v", rec.Code, rec.Body, km.createdUntil)
	}

	km = &mockKeyManager{createResult: &secrets.CreateKeyResult{ClientID: "c", APIKey: "k"}}
	rec = callHandler(t, newHandlerWithMocks(lister, km), "POST", "/api/keys", map[string]any{"modelName": "m"}, ada)
	if rec.Code != http.StatusCreated || km.createdUntil != nil {
		t.Fatalf("no expiry: %d, expiry %v", rec.Code, km.createdUntil)
	}
}

func TestCreateKeyRefusesAnExpiryTooSoon(t *testing.T) {
	lister := &mockModelLister{models: []models.ModelInfo{{Name: "m"}}}
	for _, at := range []time.Time{time.Now().Add(-time.Hour), time.Now().Add(time.Minute)} {
		km := &mockKeyManager{createResult: &secrets.CreateKeyResult{ClientID: "c", APIKey: "k"}}
		rec := callHandler(t, newHandlerWithMocks(lister, km), "POST", "/api/keys", map[string]any{"modelName": "m", "expiresAt": at.Format(time.RFC3339)}, ada)
		if rec.Code != http.StatusBadRequest || km.createdUntil != nil {
			t.Fatalf("expiry %v: %d %s", at, rec.Code, rec.Body)
		}
	}
}
