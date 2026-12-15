package main

import (
	"bytes"
	"context"
	"errors"
	"log/slog"
	"strings"
	"testing"
	"time"

	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/secrets"
)

type fakeExpirer struct {
	revoked []secrets.KeyInfo
	err     error
	at      time.Time
}

func (f *fakeExpirer) RevokeExpired(_ context.Context, now time.Time) ([]secrets.KeyInfo, error) {
	f.at = now
	return f.revoked, f.err
}

func TestSweepLogsWhatItRevokedAndFailures(t *testing.T) {
	var buf bytes.Buffer
	logger := slog.New(slog.NewTextHandler(&buf, nil))
	now := time.Date(2026, 12, 14, 12, 0, 0, 0, time.UTC)
	f := &fakeExpirer{revoked: []secrets.KeyInfo{{ClientID: "k1", Creator: "ada", ModelName: "m"}}, err: errors.New("api server down")}
	sweepExpired(context.Background(), f, now, logger)
	out := buf.String()
	if !f.at.Equal(now) || !strings.Contains(out, "revoked an expired key") || !strings.Contains(out, "clientID=k1") || !strings.Contains(out, "revoking some expired keys failed") {
		t.Fatalf("log %s", out)
	}
	if strings.Contains(out, "sk-") {
		t.Fatal("a key value was logged")
	}
}
