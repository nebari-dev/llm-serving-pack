package secrets

import (
	"context"
	"crypto/rand"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"time"

	corev1 "k8s.io/api/core/v1"
	apierrors "k8s.io/apimachinery/pkg/api/errors"
	"k8s.io/apimachinery/pkg/types"
	"sigs.k8s.io/controller-runtime/pkg/client"
)

// KeyInfo contains metadata about an API key (never the key value itself).
type KeyInfo struct {
	ClientID string `json:"clientId"`
	Creator  string `json:"creator"`
	// CreatorSubject is the creator's OIDC subject. Empty for keys minted
	// before it was recorded, and when the key manager runs in dev mode.
	CreatorSubject string `json:"creatorSubject,omitempty"`
	// InferredSubject is, for a key with no CreatorSubject, the subject the
	// key-owner lookup inferred from the creator's username in the identity
	// record (BackfillInferredSubject). Lookups and limits use it; the
	// OpenMeter customer sync does not, since a username may be reused.
	InferredSubject string `json:"inferredSubject,omitempty"`
	// CreatorGroups are the creator's OIDC groups when they minted the key.
	// Usage reports use them to total usage per team.
	CreatorGroups []string  `json:"creatorGroups,omitempty"`
	Description   string    `json:"description"`
	CreatedAt     time.Time `json:"createdAt"`
	ModelName     string    `json:"modelName"`
	Namespace     string    `json:"namespace"`
	// ExpiresAt, when set, is when the key stops working: the key manager's
	// expiry sweep revokes it then (RevokeExpired). Nil never expires.
	ExpiresAt *time.Time `json:"expiresAt,omitempty"`
	// RevokedAt is set on what a revoked key leaves in the metadata
	// ConfigMap: who minted it, kept so usage recorded with the key can
	// still be attributed after the key is gone. Key listings skip these.
	RevokedAt *time.Time `json:"revokedAt,omitempty"`
}

// RevokedKeyRetention is how long a revoked key's owner stays in the
// metadata ConfigMap. It covers usage records processed late (a collector
// outage, a replay of the gateway's log) and the next OpenMeter customer
// sync; older entries are dropped so the ConfigMap (at most 1 MiB) does not
// fill up and stop new keys being minted.
const RevokedKeyRetention = 90 * 24 * time.Hour

// Creator is the user minting a key.
type Creator struct {
	// Username is the human-readable name key ownership is checked against.
	Username string
	// Subject is the user's OIDC subject ("sub" claim), their stable identity.
	Subject string
	// Groups are the user's OIDC groups.
	Groups []string
}

// CreateKeyResult is returned when a new key is created.
type CreateKeyResult struct {
	ClientID string // e.g., "user-chuck-phi4-mini-<32-hex-sha256>-<16-hex-random>" (user, model, pair hash, random part)
	APIKey   string // e.g., "sk-abc123..." - only returned once at creation time
}

// Manager handles API key CRUD via K8s Secrets and ConfigMaps.
type Manager struct {
	client    client.Client
	namespace string // the llm-api-keys namespace
}

// NewManager creates a new Manager.
func NewManager(c client.Client, namespace string) *Manager {
	return &Manager{client: c, namespace: namespace}
}

// secretName returns the name of the Secret for a model.
func secretName(modelName string) string {
	return modelName + "-api-keys"
}

// sanitizeUsernameForKey converts a username into a form that is valid as a
// Kubernetes Secret/ConfigMap data key. K8s data keys must match
// [-._a-zA-Z0-9]+, so SSO email usernames (e.g. "alice@example.com") would
// otherwise cause the API server to reject the update.
//
// Already-valid input is returned unchanged so the common ASCII case keeps
// human-readable clientIDs. When sanitization is needed, "@" becomes "-at-"
// and any other disallowed byte becomes "-"; a truncated SHA-256 hash of
// the raw username is then appended so two distinct raw usernames that
// would otherwise collide (e.g. "alice@example.com" vs literal
// "alice-at-example.com") get unique keys.
//
// The original (unsanitized) username is still recorded in KeyInfo.Creator
// so ownership lookups work against the raw value. Empty input returns ""
// and must be rejected by the caller before composing a data key.
func sanitizeUsernameForKey(username string) string {
	if username == "" {
		return ""
	}
	// Fast path: if every byte is already valid, return as-is to avoid
	// allocating and to keep clientIDs human-readable for ASCII users.
	if isValidDataKeyName(username) {
		return username
	}
	var b strings.Builder
	b.Grow(len(username) + 33) // worst case "@"-only inputs grow ~4x; the "-<32-hex>" hash suffix is 33
	for i := 0; i < len(username); i++ {
		c := username[i]
		switch {
		case c == '@':
			b.WriteString("-at-")
		case isValidDataKeyByte(c):
			b.WriteByte(c)
		default:
			b.WriteByte('-')
		}
	}
	fmt.Fprintf(&b, "-%s", shortHash(username))
	return b.String()
}

// isValidDataKeyByte reports whether c is allowed in a Kubernetes
// Secret/ConfigMap data key.
func isValidDataKeyByte(c byte) bool {
	switch {
	case c >= 'a' && c <= 'z':
		return true
	case c >= 'A' && c <= 'Z':
		return true
	case c >= '0' && c <= '9':
		return true
	case c == '-' || c == '.' || c == '_':
		return true
	}
	return false
}

// isValidDataKeyName reports whether s contains only bytes allowed in a
// Kubernetes Secret/ConfigMap data key.
func isValidDataKeyName(s string) bool {
	if s == "" {
		return false
	}
	for i := 0; i < len(s); i++ {
		if !isValidDataKeyByte(s[i]) {
			return false
		}
	}
	return true
}

// shortHash returns a hex-encoded, 128-bit-truncated SHA-256 over the given
// parts joined with a NUL byte (so ("a","bc") and ("ab","c") hash to different
// values). It disambiguates client IDs whose human-readable
// "user-<user>-<model>-" prefix would otherwise compose identically - e.g.
// ("mary","jane-chat") vs ("mary-jane","chat") - and keeps two raw usernames
// that sanitize to the same data-key form distinct.
//
// A duplicate client ID across two models' api-keys Secrets recreates the
// cross-model authorization bypass, because Envoy Gateway uses the first of any
// client ID duplicated across the pooled credentialRefs (#116, #122). The
// previous 32-bit FNV-1a hash made such collisions cheap to construct; truncated
// SHA-256 makes them computationally infeasible. The client ID is a public
// authorization principal, not a secret, so a deterministic hash - reproducible
// for tests and debugging - is the right tool: uniqueness, not unpredictability,
// is the property that matters.
func shortHash(parts ...string) string {
	h := sha256.New()
	for i, p := range parts {
		if i > 0 {
			_, _ = h.Write([]byte{0})
		}
		_, _ = h.Write([]byte(p))
	}
	sum := h.Sum(nil)
	return hex.EncodeToString(sum[:16])
}

// configMapName returns the name of the ConfigMap for a model.
func configMapName(modelName string) string {
	return modelName + "-api-key-metadata"
}

// randomHex returns n random bytes, hex-encoded.
func randomHex(n int) (string, error) {
	b := make([]byte, n)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generating random bytes: %w", err)
	}
	return hex.EncodeToString(b), nil
}

// generateAPIKey generates a new API key with sk- prefix and 32 random base64url characters.
func generateAPIKey() (string, error) {
	// 24 random bytes => 32 base64url characters (no padding)
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", fmt.Errorf("generating random bytes: %w", err)
	}
	encoded := base64.RawURLEncoding.EncodeToString(b)
	return "sk-" + encoded, nil
}

// getSecret fetches the Secret for a model, returning a descriptive error if not found.
func (m *Manager) getSecret(ctx context.Context, modelName string) (*corev1.Secret, error) {
	secret := &corev1.Secret{}
	key := types.NamespacedName{Namespace: m.namespace, Name: secretName(modelName)}
	if err := m.client.Get(ctx, key, secret); err != nil {
		return nil, fmt.Errorf("API key secret not found for model %s - has the operator created it?: %w", modelName, err)
	}
	return secret, nil
}

// getConfigMap fetches the ConfigMap for a model, returning a descriptive error if not found.
func (m *Manager) getConfigMap(ctx context.Context, modelName string) (*corev1.ConfigMap, error) {
	cm := &corev1.ConfigMap{}
	key := types.NamespacedName{Namespace: m.namespace, Name: configMapName(modelName)}
	if err := m.client.Get(ctx, key, cm); err != nil {
		return nil, fmt.Errorf("API key metadata ConfigMap not found for model %s - has the operator created it?: %w", modelName, err)
	}
	return cm, nil
}

// CreateKey generates a new API key for a model, writes it to the Secret,
// and stores metadata in the ConfigMap. Returns the key (only time it's shown).
func (m *Manager) CreateKey(ctx context.Context, modelName string, creator Creator, description string) (*CreateKeyResult, error) {
	return m.CreateKeyUntil(ctx, modelName, creator, description, nil)
}

// CreateKeyUntil is CreateKey for a key that expires at expiresAt (nil:
// never). It does not check that expiresAt is in the future; callers do.
func (m *Manager) CreateKeyUntil(ctx context.Context, modelName string, creator Creator, description string, expiresAt *time.Time) (*CreateKeyResult, error) {
	if creator.Username == "" {
		return nil, fmt.Errorf("username is required")
	}
	const maxRetries = 3

	for attempt := 0; attempt < maxRetries; attempt++ {
		result, err := m.createKeyOnce(ctx, modelName, creator, description, expiresAt)
		if err == nil {
			return result, nil
		}
		// On conflict, retry; on other errors, return immediately.
		if !isConflict(err) {
			return nil, err
		}
	}
	return nil, fmt.Errorf("creating key for model %s: too many conflicts", modelName)
}

func (m *Manager) createKeyOnce(ctx context.Context, modelName string, creator Creator, description string, expiresAt *time.Time) (*CreateKeyResult, error) {
	username := creator.Username
	secret, err := m.getSecret(ctx, modelName)
	if err != nil {
		return nil, err
	}
	cm, err := m.getConfigMap(ctx, modelName)
	if err != nil {
		return nil, err
	}

	// The clientID is scoped by BOTH username and model: the operator pools
	// every model's api-keys Secret into each model's SecurityPolicy
	// credentialRefs (model-scoped auth), and forwards the matched data key as
	// the x-llm-client-id used for per-model authorization. A clientID that
	// repeats across models - e.g. "user-<name>-1" for the first key of every
	// model - collides in that pooled set, so one model's key both
	// authenticates and authorizes for another, and the user's other keys fail
	// to authenticate at all (only one value survives per duplicated key).
	//
	// A hyphen-joined "user-<name>-<model>" is still ambiguous because both
	// parts legitimately contain hyphens: ("mary", "jane-chat") and
	// ("mary-jane", "chat") compose identically. A truncated SHA-256 of the
	// length-delimited (username, model) pair is appended so distinct pairs mint
	// distinct client IDs (collisions are computationally infeasible; the former
	// 32-bit FNV-1a made them cheap to construct). KeyInfo.Creator below
	// preserves the raw username for ownership checks.
	safeUsername := sanitizeUsernameForKey(username)
	safeModel := sanitizeUsernameForKey(modelName)

	// The last part is random, never a sequence number. Usage records and
	// OpenMeter customers name a key by its client ID long after the key is
	// revoked, so a client ID must never be issued twice: a reissued ID would
	// bill the new key's usage to whoever held the old one, and a sequence
	// counted from the live keys reissues a revoked key's number. 64 random
	// bits make a repeat practically impossible; the loop still refuses one
	// that names a live key, so a live credential is never overwritten.
	userPrefix := fmt.Sprintf("user-%s-%s-%s-", safeUsername, safeModel, shortHash(username, modelName))
	var clientID string
	for {
		suffix, err := randomHex(8)
		if err != nil {
			return nil, fmt.Errorf("generating client ID: %w", err)
		}
		clientID = userPrefix + suffix
		_, inSecret := secret.Data[clientID]
		_, inCM := cm.Data[clientID]
		if !inSecret && !inCM {
			break
		}
	}

	apiKey, err := generateAPIKey()
	if err != nil {
		return nil, fmt.Errorf("generating API key: %w", err)
	}

	// Write the key to the Secret.
	if secret.Data == nil {
		secret.Data = make(map[string][]byte)
	}
	secret.Data[clientID] = []byte(apiKey)
	if err := m.client.Update(ctx, secret); err != nil {
		return nil, fmt.Errorf("updating Secret for model %s: %w", modelName, err)
	}

	// Write metadata to the ConfigMap.
	info := KeyInfo{
		ClientID:       clientID,
		Creator:        username,
		CreatorSubject: creator.Subject,
		CreatorGroups:  creator.Groups,
		Description:    description,
		CreatedAt:      time.Now().UTC().Truncate(time.Second),
		ModelName:      modelName,
		Namespace:      m.namespace,
	}
	if expiresAt != nil {
		at := expiresAt.UTC().Truncate(time.Second)
		info.ExpiresAt = &at
	}
	infoJSON, err := json.Marshal(info)
	if err != nil {
		return nil, fmt.Errorf("marshaling key metadata: %w", err)
	}
	if cm.Data == nil {
		cm.Data = make(map[string]string)
	}
	cm.Data[clientID] = string(infoJSON)
	if err := m.client.Update(ctx, cm); err != nil {
		return nil, fmt.Errorf("updating ConfigMap for model %s: %w", modelName, err)
	}

	return &CreateKeyResult{
		ClientID: clientID,
		APIKey:   apiKey,
	}, nil
}

// ListKeys returns metadata for all keys belonging to a model.
func (m *Manager) ListKeys(ctx context.Context, modelName string) ([]KeyInfo, error) {
	cm, err := m.getConfigMap(ctx, modelName)
	if err != nil {
		return nil, err
	}
	return liveKeys(parseConfigMapKeys(cm)), nil
}

// ListKeysForUser returns metadata for keys created by a specific user across all models.
func (m *Manager) ListKeysForUser(ctx context.Context, username string) ([]KeyInfo, error) {
	all, err := m.ListAllKeys(ctx)
	if err != nil {
		return nil, err
	}
	var result []KeyInfo
	for _, info := range all {
		if info.Creator == username {
			result = append(result, info)
		}
	}
	return result, nil
}

// ListAllKeys returns metadata for every key across all models.
func (m *Manager) ListAllKeys(ctx context.Context) ([]KeyInfo, error) {
	all, err := m.ListAllKeysIncludingRevoked(ctx)
	if err != nil {
		return nil, err
	}
	return liveKeys(all), nil
}

// ListAllKeysIncludingRevoked returns metadata for every key across all
// models, and the owners of keys revoked within RevokedKeyRetention
// (RevokedAt set). The usage pipeline uses it to attribute usage recorded
// with a key that has since been revoked.
func (m *Manager) ListAllKeysIncludingRevoked(ctx context.Context) ([]KeyInfo, error) {
	// List all ConfigMaps in the namespace and filter by label/name to find API key metadata ConfigMaps.
	allCMs := &corev1.ConfigMapList{}
	if err := m.client.List(ctx, allCMs, client.InNamespace(m.namespace)); err != nil {
		return nil, fmt.Errorf("listing ConfigMaps: %w", err)
	}

	var result []KeyInfo
	for i := range allCMs.Items {
		cm := &allCMs.Items[i]
		// Only process ConfigMaps that are API key metadata ConfigMaps (have the label).
		if _, ok := cm.Labels["llm.nebari.dev/model-name"]; !ok {
			continue
		}
		// Only process ConfigMaps with the -api-key-metadata suffix.
		if !strings.HasSuffix(cm.Name, "-api-key-metadata") {
			continue
		}
		result = append(result, parseConfigMapKeys(cm)...)
	}
	return result, nil
}

// RevokeKey removes a key from the Secret and marks its metadata in the
// ConfigMap as revoked. The two writes are separate: a revoke that removed the
// key from the Secret but failed to write the ConfigMap leaves a record that
// still reads as live. Revoking that key again finishes the job, so a retry,
// the owner, an admin or the next expiry sweep clears it.
func (m *Manager) RevokeKey(ctx context.Context, modelName, clientID string) error {
	const maxRetries = 3

	for attempt := 0; attempt < maxRetries; attempt++ {
		err := m.revokeKeyOnce(ctx, modelName, clientID)
		if err == nil {
			return nil
		}
		if !isConflict(err) {
			return err
		}
	}
	return fmt.Errorf("revoking key %s for model %s: too many conflicts", clientID, modelName)
}

func (m *Manager) revokeKeyOnce(ctx context.Context, modelName, clientID string) error {
	secret, err := m.getSecret(ctx, modelName)
	if err != nil {
		return err
	}
	cm, err := m.getConfigMap(ctx, modelName)
	if err != nil {
		return err
	}

	var keyInfo KeyInfo
	// recordLive: the ConfigMap still lists the key as live.
	recordLive := false
	if v, ok := cm.Data[clientID]; ok {
		// A key without readable metadata is still revoked; its owner is
		// then unknown, as it already was.
		err := json.Unmarshal([]byte(v), &keyInfo)
		recordLive = err == nil && keyInfo.RevokedAt == nil
	}

	// The key is live when the Secret holds it. With no key in the Secret
	// but a live record, an earlier revoke got as far as the Secret: go on
	// and write the record. A mint writes the Secret first, so this is
	// never a key still being created.
	_, inSecret := secret.Data[clientID]
	if !inSecret && !recordLive {
		return fmt.Errorf("key %q for model %s: %w", clientID, modelName, ErrKeyNotFound)
	}

	if inSecret {
		delete(secret.Data, clientID)
		if err := m.client.Update(ctx, secret); err != nil {
			return fmt.Errorf("updating Secret for model %s: %w", modelName, err)
		}
	}

	// Keep who minted the key, so usage recorded with it can still be
	// attributed, and drop what older revoked keys left behind.
	now := time.Now().UTC().Truncate(time.Second)
	for id, info := range parseConfigMapEntries(cm) {
		if info.RevokedAt != nil && now.Sub(*info.RevokedAt) > RevokedKeyRetention {
			delete(cm.Data, id)
		}
	}
	tombstone, err := json.Marshal(KeyInfo{
		ClientID:        clientID,
		Creator:         keyInfo.Creator,
		CreatorSubject:  keyInfo.CreatorSubject,
		InferredSubject: keyInfo.InferredSubject,
		CreatorGroups:   keyInfo.CreatorGroups,
		CreatedAt:       keyInfo.CreatedAt,
		ModelName:       keyInfo.ModelName,
		Namespace:       keyInfo.Namespace,
		ExpiresAt:       keyInfo.ExpiresAt,
		RevokedAt:       &now,
	})
	if err != nil {
		return fmt.Errorf("marshaling revoked key metadata: %w", err)
	}
	if cm.Data == nil {
		cm.Data = make(map[string]string)
	}
	cm.Data[clientID] = string(tombstone)
	if err := m.client.Update(ctx, cm); err != nil {
		return fmt.Errorf("updating ConfigMap for model %s: %w", modelName, err)
	}

	return nil
}

// BackfillInferredSubject stores subject as the inferred subject of the key
// clientID of modelName, when the key has neither a creator subject nor an
// inferred one: a key minted before creator subjects were stored, whose
// creator the key-owner lookup has found by username. CreatorSubject is
// never written, and a subject already on the key is never changed. It
// returns the subject the key answers to afterwards (CreatorSubject, else
// InferredSubject), which is another one when the key already had one, or
// another replica stored one first.
//
// Only the key's metadata ConfigMap is written, never the Secret holding the
// key value. The update carries the resourceVersion read, so it never
// overwrites a concurrent mint, revoke or backfill: on a conflict it reads
// again and retries.
func (m *Manager) BackfillInferredSubject(ctx context.Context, modelName, clientID, subject string) (string, error) {
	if subject == "" {
		return "", fmt.Errorf("backfilling key %s: no subject", clientID)
	}
	const maxRetries = 3
	for attempt := 0; attempt < maxRetries; attempt++ {
		stored, err := m.backfillOnce(ctx, modelName, clientID, subject)
		if err == nil {
			return stored, nil
		}
		if !apierrors.IsConflict(err) {
			return "", err
		}
	}
	return "", fmt.Errorf("backfilling key %s for model %s: too many conflicts", clientID, modelName)
}

func (m *Manager) backfillOnce(ctx context.Context, modelName, clientID, subject string) (string, error) {
	cm, err := m.getConfigMap(ctx, modelName)
	if err != nil {
		return "", err
	}
	raw, ok := cm.Data[clientID]
	if !ok {
		return "", fmt.Errorf("backfilling key %s: no metadata for it in model %s", clientID, modelName)
	}
	var info KeyInfo
	if err := json.Unmarshal([]byte(raw), &info); err != nil {
		return "", fmt.Errorf("backfilling key %s: unreadable metadata in model %s", clientID, modelName)
	}
	if info.CreatorSubject != "" {
		return info.CreatorSubject, nil
	}
	if info.InferredSubject != "" {
		return info.InferredSubject, nil
	}
	info.InferredSubject = subject
	b, err := json.Marshal(info)
	if err != nil {
		return "", fmt.Errorf("backfilling key %s: encoding its metadata: %w", clientID, err)
	}
	cm.Data[clientID] = string(b)
	if err := m.client.Update(ctx, cm); err != nil {
		return "", fmt.Errorf("backfilling key %s: updating ConfigMap for model %s: %w", clientID, modelName, err)
	}
	return subject, nil
}

// RevokeExpired revokes every live key whose expiry is at or before now,
// as RevokeKey does, and returns the keys it revoked. A key another replica
// revoked first is skipped. A key that can't be revoked does not stop the
// sweep: the others are still revoked, and the error returned joins every
// failure.
func (m *Manager) RevokeExpired(ctx context.Context, now time.Time) ([]KeyInfo, error) {
	keys, err := m.ListAllKeys(ctx)
	if err != nil {
		return nil, err
	}
	var revoked []KeyInfo
	var failed []error
	for _, k := range keys {
		if k.ExpiresAt == nil || k.ExpiresAt.After(now) {
			continue
		}
		if err := m.RevokeKey(ctx, k.ModelName, k.ClientID); err != nil {
			if !errors.Is(err, ErrKeyNotFound) {
				failed = append(failed, err)
			}
			continue
		}
		revoked = append(revoked, k)
	}
	return revoked, errors.Join(failed...)
}

// ErrKeyNotFound is returned for a key that is not live: never minted,
// revoked, or with no readable metadata.
var ErrKeyNotFound = errors.New("key not found")

// MaxDescriptionLength is the longest description RenameKey stores, in bytes.
const MaxDescriptionLength = 200

// RenameKey replaces the description of the live key clientID of modelName.
// Only the metadata ConfigMap is written, never the Secret holding the key,
// so the key keeps working throughout. The update carries the
// resourceVersion read and retries on a conflict.
func (m *Manager) RenameKey(ctx context.Context, modelName, clientID, description string) (KeyInfo, error) {
	if len(description) > MaxDescriptionLength {
		return KeyInfo{}, fmt.Errorf("description is longer than %d bytes", MaxDescriptionLength)
	}
	const maxRetries = 3
	for attempt := 0; attempt < maxRetries; attempt++ {
		info, err := m.renameOnce(ctx, modelName, clientID, description)
		if err == nil || !isConflict(err) {
			return info, err
		}
	}
	return KeyInfo{}, fmt.Errorf("renaming key %s for model %s: too many conflicts", clientID, modelName)
}

func (m *Manager) renameOnce(ctx context.Context, modelName, clientID, description string) (KeyInfo, error) {
	cm, err := m.getConfigMap(ctx, modelName)
	if err != nil {
		return KeyInfo{}, err
	}
	info, ok := parseConfigMapEntries(cm)[clientID]
	if !ok || info.RevokedAt != nil {
		return KeyInfo{}, ErrKeyNotFound
	}
	if info.Description == description {
		return info, nil
	}
	info.Description = description
	b, err := json.Marshal(info)
	if err != nil {
		return KeyInfo{}, fmt.Errorf("renaming key %s: encoding its metadata: %w", clientID, err)
	}
	cm.Data[clientID] = string(b)
	if err := m.client.Update(ctx, cm); err != nil {
		return KeyInfo{}, fmt.Errorf("renaming key %s: updating ConfigMap for model %s: %w", clientID, modelName, err)
	}
	return info, nil
}

// parseConfigMapKeys parses all KeyInfo entries, revoked ones included, from
// a ConfigMap's data map.
func parseConfigMapKeys(cm *corev1.ConfigMap) []KeyInfo {
	var result []KeyInfo
	for _, info := range parseConfigMapEntries(cm) {
		result = append(result, info)
	}
	return result
}

// parseConfigMapEntries parses a ConfigMap's KeyInfo entries by data key,
// skipping any that are not valid KeyInfo JSON.
func parseConfigMapEntries(cm *corev1.ConfigMap) map[string]KeyInfo {
	result := make(map[string]KeyInfo, len(cm.Data))
	for k, v := range cm.Data {
		var info KeyInfo
		if err := json.Unmarshal([]byte(v), &info); err != nil {
			continue
		}
		result[k] = info
	}
	return result
}

// liveKeys returns the keys that have not been revoked.
func liveKeys(keys []KeyInfo) []KeyInfo {
	var result []KeyInfo
	for _, k := range keys {
		if k.RevokedAt == nil {
			result = append(result, k)
		}
	}
	return result
}

// isConflict returns true if the error is, or wraps, a Kubernetes conflict
// (409): an update that carried a stale resourceVersion.
func isConflict(err error) bool {
	return apierrors.IsConflict(err)
}
