// Package spendcache keeps every subject's spend for the current limit
// period in memory, refreshed from OpenMeter in the background, so a limit
// decision never waits on OpenMeter.
package spendcache

import (
	"context"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/nebari-dev/llm-serving-pack/shared/limits"
	"github.com/nebari-dev/llm-serving-pack/shared/spend"
)

// Cache is the in-memory spend of every subject in the current calendar
// month (UTC). Run refreshes it; Spent reads it and never calls OpenMeter.
//
// A failed refresh keeps the last totals, which stay in use at any age
// within the month they were taken for. At the month boundary they are
// dropped: Spent reports not loaded until a refresh for the new month
// succeeds.
type Cache struct {
	Costs spend.Costs
	// Every is the time between refreshes; it must be positive.
	Every time.Duration
	// Now is the clock; nil means time.Now.
	Now func() time.Time

	snap atomic.Pointer[snapshot]
}

// snapshot is the result of one successful refresh. It is never changed
// after it is stored.
type snapshot struct {
	period time.Time // start of the month the totals are for
	at     time.Time // when the refresh that produced it started
	totals map[string]limits.Amount
}

func (c *Cache) now() time.Time {
	if c.Now == nil {
		return time.Now()
	}
	return c.Now()
}

// Run refreshes with spend.All at once and then every Every until ctx ends.
// Each refresh runs on ctx, never on a request's context.
func (c *Cache) Run(ctx context.Context) {
	t := time.NewTicker(c.Every)
	defer t.Stop()
	for {
		if ctx.Err() != nil {
			return
		}
		// A failure keeps the last totals. spend errors carry OpenMeter's
		// status only, never its body or a credential.
		if err := c.refresh(ctx); err != nil && ctx.Err() == nil {
			slog.Default().Warn("spend refresh failed; keeping the last totals", "error", err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}

// refresh reads the current month's totals and swaps them in. On error the
// previous totals are kept.
func (c *Cache) refresh(ctx context.Context) error {
	now := c.now()
	start, end := limits.Period(now)
	totals, err := spend.All(ctx, c.Costs, start, end)
	if err != nil {
		return err
	}
	c.snap.Store(&snapshot{period: start, at: now, totals: totals})
	return nil
}

// Spent is subject's spend in the current month, the time since the last
// successful refresh, and whether the totals are loaded for the current
// month. A subject absent from loaded totals has spent nothing. Before any
// successful refresh the age is 0.
func (c *Cache) Spent(subject string) (limits.Amount, time.Duration, bool) {
	s := c.snap.Load()
	if s == nil {
		return limits.Amount{}, 0, false
	}
	now := c.now()
	age := since(now, s.at)
	if start, _ := limits.Period(now); !s.period.Equal(start) {
		return limits.Amount{}, age, false
	}
	return s.totals[subject], age, true
}

// Age is the time since the last successful refresh, for the
// llm.limit.spend_age gauge. ok is false before any refresh has succeeded.
func (c *Cache) Age() (age time.Duration, ok bool) {
	s := c.snap.Load()
	if s == nil {
		return 0, false
	}
	return since(c.now(), s.at), true
}

// since is now - t, or 0 when the clock has stepped back before t.
func since(now, t time.Time) time.Duration {
	if d := now.Sub(t); d > 0 {
		return d
	}
	return 0
}
