// Package sources holds the limit checker's readers of the key manager's
// state: the limits ConfigMap (Limits) and the key-owners lookup (Owners).
package sources

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/nebari-dev/llm-serving-pack/limit-checker/internal/check"
)

// DefaultLookupTimeout bounds one key-owners request when Owners.HTTP is
// nil. It is shorter than Envoy's default ext_proc messageTimeout (200ms),
// so a slow key manager fails the lookup open before Envoy gives up on the
// check.
const DefaultLookupTimeout = 150 * time.Millisecond

// maxAnswerBytes caps how much of a key-owners answer is read.
const maxAnswerBytes = 1 << 20

// Owners is a check.Owners over the key manager's
// GET /internal/v1/key-owners/{clientID} (contract P13). An answer naming
// an owner is cached for TTL, a negative one (unknown key, or no subject)
// for NegativeTTL; errors are not cached. The owner's current
// groups are answered only when the key manager recorded them less than
// check.GroupsMaxAge before Now() at the time of the call (also for an
// answer from the cache); the groups frozen on the key at minting are never
// used.
//
// Errors carry the status or the transport failure, never the answer's
// body.
type Owners struct {
	// BaseURL is the key manager's internal address, e.g.
	// http://key-manager:8081.
	BaseURL string
	// HTTP makes the requests; its Timeout must be shorter than the
	// extension policy's messageTimeout. Nil uses a client with
	// DefaultLookupTimeout.
	HTTP *http.Client
	// TTL is how long an answer naming an owner is reused.
	TTL time.Duration
	// NegativeTTL is how long a negative answer (an unknown key, or a key
	// found with no subject) is reused; zero means TTL. Keep it short: the
	// key manager may not have read a key minted moments ago.
	NegativeTTL time.Duration
	// Now is the clock; nil is time.Now.
	Now func() time.Time

	mu        sync.Mutex
	cache     map[string]ownerEntry
	lastSweep time.Time
}

// ownerAnswer is the part of a P13 answer the checker reads. Mint-time
// `groups` is left out on purpose.
type ownerAnswer struct {
	Subject          string     `json:"subject"`
	CurrentGroups    []string   `json:"currentGroups"`
	GroupsRecorded   bool       `json:"groupsRecorded"`
	GroupsRecordedAt *time.Time `json:"groupsRecordedAt"`
}

type ownerEntry struct {
	answer    ownerAnswer
	found     bool
	fetchedAt time.Time
}

var defaultHTTP = &http.Client{Timeout: DefaultLookupTimeout}

// Owner implements check.Owners.
func (o *Owners) Owner(ctx context.Context, clientID string) (subject string, groups []string, found bool, err error) {
	now := o.now()
	e, ok := o.cached(clientID, now)
	if !ok {
		e, err = o.fetch(ctx, clientID)
		if err != nil {
			return "", nil, false, err
		}
		e.fetchedAt = now
		o.store(clientID, e)
	}
	if !e.found {
		return "", nil, false, nil
	}
	return e.answer.Subject, e.answer.groups(now), true, nil
}

// groups are the owner's current groups when they were recorded less than
// check.GroupsMaxAge before now, and nil otherwise.
func (a ownerAnswer) groups(now time.Time) []string {
	if !a.GroupsRecorded || a.GroupsRecordedAt == nil || now.Sub(*a.GroupsRecordedAt) >= check.GroupsMaxAge {
		return nil
	}
	return slices.Clone(a.CurrentGroups)
}

func (o *Owners) now() time.Time {
	if o.Now != nil {
		return o.Now()
	}
	return time.Now()
}

// ttl is how long e is reused.
func (o *Owners) ttl(e ownerEntry) time.Duration {
	if (!e.found || e.answer.Subject == "") && o.NegativeTTL > 0 {
		return o.NegativeTTL
	}
	return o.TTL
}

func (o *Owners) cached(clientID string, now time.Time) (ownerEntry, bool) {
	o.mu.Lock()
	defer o.mu.Unlock()
	e, ok := o.cache[clientID]
	if !ok || now.Sub(e.fetchedAt) >= o.ttl(e) {
		return ownerEntry{}, false
	}
	return e, true
}

// store caches e, and at most once per TTL drops the entries that have
// expired, so keys seen once do not stay in memory.
func (o *Owners) store(clientID string, e ownerEntry) {
	o.mu.Lock()
	defer o.mu.Unlock()
	if o.cache == nil {
		o.cache = map[string]ownerEntry{}
	}
	if e.fetchedAt.Sub(o.lastSweep) >= o.TTL {
		for id, old := range o.cache {
			if e.fetchedAt.Sub(old.fetchedAt) >= o.TTL {
				delete(o.cache, id)
			}
		}
		o.lastSweep = e.fetchedAt
	}
	o.cache[clientID] = e
}

func (o *Owners) fetch(ctx context.Context, clientID string) (ownerEntry, error) {
	u := strings.TrimSuffix(o.BaseURL, "/") + "/internal/v1/key-owners/" + url.PathEscape(clientID)
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, u, nil)
	if err != nil {
		return ownerEntry{}, fmt.Errorf("key-owners lookup: building request: %w", err)
	}
	hc := o.HTTP
	if hc == nil {
		hc = defaultHTTP
	}
	resp, err := hc.Do(req)
	if err != nil {
		return ownerEntry{}, fmt.Errorf("key-owners lookup: %w", err)
	}
	defer func() {
		_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, maxAnswerBytes))
		_ = resp.Body.Close()
	}()
	switch resp.StatusCode {
	case http.StatusOK:
		var a ownerAnswer
		if err := json.NewDecoder(io.LimitReader(resp.Body, maxAnswerBytes)).Decode(&a); err != nil {
			return ownerEntry{}, fmt.Errorf("key-owners lookup: decoding the answer: %w", err)
		}
		return ownerEntry{answer: a, found: true}, nil
	case http.StatusNotFound:
		return ownerEntry{}, nil
	default:
		return ownerEntry{}, fmt.Errorf("key-owners lookup: status %d", resp.StatusCode)
	}
}
