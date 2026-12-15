// Package lastused reads when each API key was last used from OpenMeter's
// llm_requests meter, which the usage collector feeds with one event per
// gateway request carrying the key's client ID as `api_key`.
package lastused

import (
	"context"
	"net/url"
	"sync"
	"time"

	"github.com/nebari-dev/llm-serving-pack/shared/openmeterapi"
)

// Span is how far back a key's last use is looked for. It matches
// secrets.RevokedKeyRetention: a key unused for longer reads as "not since".
const Span = 90 * 24 * time.Hour

// hourly is how far back the read is to the hour; older uses are to the day.
const hourly = 48 * time.Hour

// TTL is how long one read of OpenMeter answers every caller.
const TTL = time.Minute

// Getter is the OpenMeter call this package makes; *openmeterapi.Client is one.
type Getter interface {
	Get(ctx context.Context, path string, q url.Values, out any) error
}

// Snapshot is one read: each key's last use, and how far back it looked.
type Snapshot struct {
	// Since is the start of the read. A key with no entry was not used since.
	Since time.Time
	// At is, per client ID, the start of the hour (within the last 48 hours)
	// or the UTC day (before that) of the key's last request.
	At map[string]time.Time
}

// Reader reads and caches Snapshots. A failed read is not cached.
type Reader struct {
	om  Getter
	now func() time.Time

	mu      sync.Mutex
	snap    *Snapshot
	readAt  time.Time
	pending *call
}

type call struct {
	done chan struct{}
	snap *Snapshot
	err  error
}

// NewReader returns a Reader over om. now is the clock (time.Now when nil).
func NewReader(om Getter, now func() time.Time) *Reader {
	if now == nil {
		now = time.Now
	}
	return &Reader{om: om, now: now}
}

// NewOpenMeter returns a Reader over c on the real clock.
func NewOpenMeter(c *openmeterapi.Client) *Reader { return NewReader(c, nil) }

// Get returns a snapshot at most TTL old. Callers that miss the cache
// together share one read.
func (r *Reader) Get(ctx context.Context) (*Snapshot, error) {
	r.mu.Lock()
	if r.snap != nil && r.now().Sub(r.readAt) < TTL {
		s := r.snap
		r.mu.Unlock()
		return s, nil
	}
	if c := r.pending; c != nil {
		r.mu.Unlock()
		select {
		case <-c.done:
			return c.snap, c.err
		case <-ctx.Done():
			return nil, ctx.Err()
		}
	}
	c := &call{done: make(chan struct{})}
	r.pending = c
	r.mu.Unlock()

	// The read runs on its own deadline so one caller giving up doesn't fail
	// the others waiting on it.
	rctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	c.snap, c.err = r.read(rctx)
	cancel()

	r.mu.Lock()
	r.pending = nil
	if c.err == nil {
		r.snap, r.readAt = c.snap, r.now()
	}
	r.mu.Unlock()
	close(c.done)
	return c.snap, c.err
}

type meterRow struct {
	GroupBy     map[string]*string `json:"groupBy"`
	Value       float64            `json:"value"`
	WindowStart time.Time          `json:"windowStart"`
}

func (r *Reader) read(ctx context.Context) (*Snapshot, error) {
	now := r.now().UTC()
	// Whole UTC days for the long read, so its windows line up with the
	// meter's; whole hours for the recent one.
	since := now.Truncate(24 * time.Hour).Add(-Span)
	out := &Snapshot{Since: since, At: map[string]time.Time{}}
	for _, q := range []struct {
		from   time.Time
		window string
	}{
		{since, "DAY"},
		{now.Truncate(time.Hour).Add(-hourly), "HOUR"},
	} {
		var resp struct {
			Data []meterRow `json:"data"`
		}
		v := url.Values{
			"from":       {q.from.Format(time.RFC3339)},
			"to":         {now.Format(time.RFC3339)},
			"windowSize": {q.window},
			"groupBy":    {"api_key"},
		}
		if err := r.om.Get(ctx, "/api/v1/meters/llm_requests/query", v, &resp); err != nil {
			return nil, err
		}
		for _, row := range resp.Data {
			k := row.GroupBy["api_key"]
			if k == nil || *k == "" || row.Value <= 0 {
				continue
			}
			// The hourly read comes second and is finer: within its span it
			// replaces the day's start with the hour's.
			if at := row.WindowStart.UTC(); at.After(out.At[*k]) {
				out.At[*k] = at
			}
		}
	}
	return out, nil
}
