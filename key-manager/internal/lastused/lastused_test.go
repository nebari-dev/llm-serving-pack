package lastused

import (
	"context"
	"encoding/json"
	"errors"
	"net/url"
	"sync"
	"testing"
	"time"

	"github.com/nebari-dev/llm-serving-pack/shared/openmeterapi"
)

var now = time.Date(2026, 12, 14, 15, 30, 0, 0, time.UTC)

type fakeOM struct {
	mu    sync.Mutex
	calls []url.Values
	err   error
	// rows by windowSize
	rows map[string][]openmeterapi.MeterRow
}

func (f *fakeOM) Get(_ context.Context, path string, q url.Values, out any) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if path != "/api/v1/meters/llm_requests/query" {
		return errors.New("unexpected path " + path)
	}
	f.calls = append(f.calls, q)
	if f.err != nil {
		return f.err
	}
	b, err := json.Marshal(map[string]any{"data": f.rows[q.Get("windowSize")]})
	if err != nil {
		return err
	}
	return json.Unmarshal(b, out)
}

func row(key string, at time.Time, n float64) openmeterapi.MeterRow {
	return openmeterapi.MeterRow{GroupBy: map[string]string{"api_key": key}, Value: n, WindowStart: at}
}

func TestLastUseIsTheNewestWindowWithRequests(t *testing.T) {
	day := func(d int) time.Time { return now.Truncate(24*time.Hour).AddDate(0, 0, -d) }
	om := &fakeOM{rows: map[string][]openmeterapi.MeterRow{
		"DAY": {
			row("old", day(40), 3),
			row("old", day(60), 9),
			row("recent", day(0), 2),
			row("idle", day(5), 0), // a zero window is not a use
		},
		"HOUR": {
			row("recent", now.Truncate(time.Hour).Add(-2*time.Hour), 1),
			row("recent", now.Truncate(time.Hour).Add(-5*time.Hour), 4),
		},
	}}
	s, err := NewReader(om, func() time.Time { return now }).Get(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if want := day(0).Add(-Span); !s.Since.Equal(want) {
		t.Fatalf("since %v, want %v", s.Since, want)
	}
	if got := s.At["old"]; !got.Equal(day(40)) {
		t.Fatalf("old %v, want %v", got, day(40))
	}
	if got, want := s.At["recent"], now.Truncate(time.Hour).Add(-2*time.Hour); !got.Equal(want) {
		t.Fatalf("recent %v, want the hour %v", got, want)
	}
	if _, ok := s.At["idle"]; ok {
		t.Fatal("a key with no requests has a last use")
	}
	if len(om.calls) != 2 || om.calls[0].Get("groupBy") != "api_key" || om.calls[1].Get("from") != now.Truncate(time.Hour).Add(-hourly).Format(time.RFC3339) {
		t.Fatalf("calls %v", om.calls)
	}
}

func TestReadIsCachedAndAFailureIsNot(t *testing.T) {
	clock := now
	om := &fakeOM{err: errors.New("down")}
	r := NewReader(om, func() time.Time { return clock })
	if _, err := r.Get(context.Background()); err == nil {
		t.Fatal("want the read error")
	}
	om.err = nil
	if _, err := r.Get(context.Background()); err != nil {
		t.Fatal(err)
	}
	n := len(om.calls)
	clock = clock.Add(TTL - time.Second)
	if _, err := r.Get(context.Background()); err != nil || len(om.calls) != n {
		t.Fatalf("read again within the TTL: %d calls, err %v", len(om.calls), err)
	}
	clock = clock.Add(2 * time.Second)
	if _, err := r.Get(context.Background()); err != nil || len(om.calls) == n {
		t.Fatalf("did not read again after the TTL: err %v", err)
	}
}
