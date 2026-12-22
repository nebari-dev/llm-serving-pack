package main

import (
	"context"
	"log/slog"
	"time"

	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/secrets"
)

// expirySweepInterval is how often expired keys are revoked: a key keeps
// working at most this long past its expiry while the key manager runs.
const expirySweepInterval = time.Minute

// expirer is the key store's sweep; *secrets.Manager is one.
type expirer interface {
	RevokeExpired(ctx context.Context, now time.Time) ([]secrets.KeyInfo, error)
}

// startExpirySweep revokes expired keys now and then every
// expirySweepInterval until ctx ends. Every replica sweeps; a key another
// replica revoked first is skipped.
func startExpirySweep(ctx context.Context, keys expirer, logger *slog.Logger) {
	go func() {
		t := time.NewTicker(expirySweepInterval)
		defer t.Stop()
		for {
			sweepExpired(ctx, keys, time.Now(), logger)
			select {
			case <-ctx.Done():
				return
			case <-t.C:
			}
		}
	}()
}

// sweepExpired runs one sweep and logs what it revoked and what it could not.
func sweepExpired(ctx context.Context, keys expirer, now time.Time, logger *slog.Logger) {
	revoked, err := keys.RevokeExpired(ctx, now)
	for _, k := range revoked {
		logger.Info("revoked an expired key", "owner", k.Creator, "model", k.ModelName, "clientID", k.ClientID, "expiresAt", k.ExpiresAt)
	}
	if err != nil {
		logger.Error("revoking some expired keys failed; those keep working until a sweep succeeds", "error", err)
	}
}
