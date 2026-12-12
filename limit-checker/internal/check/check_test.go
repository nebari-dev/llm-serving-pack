package check

import (
	"context"
	"errors"
	"sync"
	"testing"
	"testing/synctest"
	"time"

	"github.com/nebari-dev/llm-serving-pack/limit-checker/internal/spendcache"
	"github.com/nebari-dev/llm-serving-pack/shared/limits"
	"github.com/nebari-dev/llm-serving-pack/shared/oidc"
	"github.com/nebari-dev/llm-serving-pack/shared/spend"
)

// The background cache is what main gives the checker as its Spend.
var _ Spend = (*spendcache.Cache)(nil)

func amt(t *testing.T, s string) limits.Amount {
	t.Helper()
	a, err := limits.ParseAmount(s)
	if err != nil {
		t.Fatalf("ParseAmount(%q): %v", s, err)
	}
	return a
}

func ptr(a limits.Amount) *limits.Amount { return &a }

type fakeLimits struct {
	set   limits.Set
	err   error
	calls int
}

func (f *fakeLimits) Current(context.Context) (limits.Set, error) {
	f.calls++
	return f.set, f.err
}

type ownerAnswer struct {
	subject string
	groups  []string
	found   bool
	err     error
}

type fakeOwners struct {
	answers map[string]ownerAnswer
	asked   []string
}

func (f *fakeOwners) Owner(_ context.Context, clientID string) (string, []string, bool, error) {
	f.asked = append(f.asked, clientID)
	a := f.answers[clientID]
	return a.subject, a.groups, a.found, a.err
}

type fakeSpend struct {
	by     map[string]limits.Amount
	age    time.Duration
	loaded bool
	asked  []string
}

func (f *fakeSpend) Spent(subject string) (limits.Amount, time.Duration, bool) {
	f.asked = append(f.asked, subject)
	if !f.loaded {
		return limits.Amount{}, f.age, false
	}
	return f.by[subject], f.age, true
}

func TestDecide(t *testing.T) {
	ten := amt(t, "10")
	five := amt(t, "5")
	zero := amt(t, "0")
	twenty := amt(t, "20")

	// set: alice has her own $10; team-a (stored as a path) has $20 and
	// team-b $5; everyone else gets the $5 default.
	set := limits.Set{
		Default: &limits.Entry{Kind: limits.KindDefault, Limit: &five},
		Groups: map[string]limits.Entry{
			"/org/team-a": {Kind: limits.KindGroup, Key: "/org/team-a", Limit: &twenty},
			"team-b":      {Kind: limits.KindGroup, Key: "team-b", Limit: &five},
		},
		People: map[string]limits.Entry{
			"alice": {Kind: limits.KindPerson, Key: "alice", Limit: &ten},
			"zed":   {Kind: limits.KindPerson, Key: "zed", Limit: &zero},
		},
	}

	tests := []struct {
		name      string
		who       Caller
		set       limits.Set
		limitsErr error
		owners    map[string]ownerAnswer
		spent     map[string]limits.Amount
		age       time.Duration
		notLoaded bool

		want       Decision
		wantOwner  []string // client ids looked up
		wantSpend  []string // subjects whose spend was read
		wantLimits int      // limits reads
	}{
		{
			name:       "person under limit passes",
			who:        Caller{Subject: "alice"},
			set:        set,
			spent:      map[string]limits.Amount{"alice": amt(t, "9.99")},
			want:       Decision{Spent: amt(t, "9.99"), Limit: ptr(ten)},
			wantSpend:  []string{"alice"},
			wantLimits: 1,
		},
		{
			name:       "person exactly at limit refused",
			who:        Caller{Subject: "alice"},
			set:        set,
			spent:      map[string]limits.Amount{"alice": amt(t, "10.00")},
			want:       Decision{Refuse: true, Spent: ten, Limit: ptr(ten)},
			wantSpend:  []string{"alice"},
			wantLimits: 1,
		},
		{
			name:       "zero limit refuses the first call",
			who:        Caller{Subject: "zed"},
			set:        set,
			want:       Decision{Refuse: true, Limit: ptr(zero)},
			wantSpend:  []string{"zed"},
			wantLimits: 1,
		},
		{
			// Q31: Caller carries no model, so the refusal holds for every
			// model, including one the person may not use.
			name:       "over-limit person refused regardless of model",
			who:        Caller{Subject: "alice", Groups: []string{"/org/team-a"}},
			set:        set,
			spent:      map[string]limits.Amount{"alice": amt(t, "12")},
			want:       Decision{Refuse: true, Spent: amt(t, "12"), Limit: ptr(ten)},
			wantSpend:  []string{"alice"},
			wantLimits: 1,
		},
		{
			// D10, Q56: OpenMeter has been down for days; the last totals
			// still say bob is over his group's limit, so he stays refused.
			name:       "over at the last refresh stays refused during an outage",
			who:        Caller{Subject: "bob", Groups: []string{"team-b"}},
			set:        set,
			spent:      map[string]limits.Amount{"bob": amt(t, "6")},
			age:        72 * time.Hour,
			want:       Decision{Refuse: true, Spent: amt(t, "6"), Limit: ptr(five)},
			wantSpend:  []string{"bob"},
			wantLimits: 1,
		},
		{
			name:       "under at the last refresh passes during an outage",
			who:        Caller{Subject: "bob", Groups: []string{"team-b"}},
			set:        set,
			spent:      map[string]limits.Amount{"bob": amt(t, "4")},
			age:        72 * time.Hour,
			want:       Decision{Spent: amt(t, "4"), Limit: ptr(five)},
			wantSpend:  []string{"bob"},
			wantLimits: 1,
		},
		{
			name:       "group in another form matches",
			who:        Caller{Subject: "carol", Groups: []string{"org/team-a"}},
			set:        set,
			spent:      map[string]limits.Amount{"carol": amt(t, "15")},
			want:       Decision{Spent: amt(t, "15"), Limit: ptr(twenty)},
			wantSpend:  []string{"carol"},
			wantLimits: 1,
		},
		{
			name:       "subject absent from the totals has spent nothing",
			who:        Caller{Subject: "dave"},
			set:        set,
			want:       Decision{Limit: ptr(five)},
			wantSpend:  []string{"dave"},
			wantLimits: 1,
		},
		{
			name:       "no limit anywhere passes",
			who:        Caller{Subject: "erin"},
			set:        limits.Set{},
			spent:      map[string]limits.Amount{"erin": amt(t, "1000")},
			want:       Decision{Spent: amt(t, "1000")},
			wantSpend:  []string{"erin"},
			wantLimits: 1,
		},
		{
			name: "api key mapped to its owner and the owner's groups",
			who:  Caller{ClientID: "key-1"},
			set:  set,
			owners: map[string]ownerAnswer{
				"key-1": {subject: "carol", groups: []string{"/org/team-a"}, found: true},
			},
			spent:      map[string]limits.Amount{"carol": amt(t, "19")},
			want:       Decision{Spent: amt(t, "19"), Limit: ptr(twenty)},
			wantOwner:  []string{"key-1"},
			wantSpend:  []string{"carol"},
			wantLimits: 1,
		},
		{
			name: "api key owner with a person entry uses it",
			who:  Caller{ClientID: "key-2"},
			set:  set,
			owners: map[string]ownerAnswer{
				"key-2": {subject: "alice", groups: []string{"/org/team-a"}, found: true},
			},
			spent:      map[string]limits.Amount{"alice": amt(t, "10")},
			want:       Decision{Refuse: true, Spent: ten, Limit: ptr(ten)},
			wantOwner:  []string{"key-2"},
			wantSpend:  []string{"alice"},
			wantLimits: 1,
		},
		{
			// No groups recorded (or a record too old): the owner's person
			// entry, then the default. Groups on the caller (frozen at
			// minting) are never used.
			name: "api key with nil groups falls to the default, never mint-time groups",
			who:  Caller{ClientID: "key-3", Subject: "mallory", Groups: []string{"/org/team-a"}},
			set:  set,
			owners: map[string]ownerAnswer{
				"key-3": {subject: "carol", found: true},
			},
			spent:      map[string]limits.Amount{"carol": amt(t, "6"), "mallory": amt(t, "0")},
			want:       Decision{Refuse: true, Spent: amt(t, "6"), Limit: ptr(five)},
			wantOwner:  []string{"key-3"},
			wantSpend:  []string{"carol"},
			wantLimits: 1,
		},
		{
			name: "api key with nil groups uses the owner's person entry",
			who:  Caller{ClientID: "key-4", Groups: []string{"/org/team-a"}},
			set:  set,
			owners: map[string]ownerAnswer{
				"key-4": {subject: "alice", found: true},
			},
			spent:      map[string]limits.Amount{"alice": amt(t, "3")},
			want:       Decision{Spent: amt(t, "3"), Limit: ptr(ten)},
			wantOwner:  []string{"key-4"},
			wantSpend:  []string{"alice"},
			wantLimits: 1,
		},
		{
			// Q10: a 404 limits the key as its own subject, as the
			// collector bills it.
			name:   "unknown key is its own subject",
			who:    Caller{ClientID: "key-gone", Groups: []string{"/org/team-a"}},
			set:    set,
			owners: map[string]ownerAnswer{"key-gone": {found: false}},
			spent: map[string]limits.Amount{
				"key-gone": amt(t, "5"),
			},
			want:       Decision{Refuse: true, Spent: five, Limit: ptr(five)},
			wantOwner:  []string{"key-gone"},
			wantSpend:  []string{"key-gone"},
			wantLimits: 1,
		},
		{
			// Q59: a key with no creator subject and no record for its
			// username answers an empty subject; the key is its own subject.
			name:       "found key with no subject is its own subject",
			who:        Caller{ClientID: "key-legacy"},
			set:        set,
			owners:     map[string]ownerAnswer{"key-legacy": {found: true}},
			spent:      map[string]limits.Amount{"key-legacy": amt(t, "1")},
			want:       Decision{Spent: amt(t, "1"), Limit: ptr(five)},
			wantOwner:  []string{"key-legacy"},
			wantSpend:  []string{"key-legacy"},
			wantLimits: 1,
		},
		{
			name: "owner lookup error fails open",
			who:  Caller{ClientID: "key-1"},
			set:  set,
			owners: map[string]ownerAnswer{
				"key-1": {err: errors.New("key manager: 503")},
			},
			spent:     map[string]limits.Amount{"key-1": amt(t, "100")},
			want:      Decision{FailOpen: "owner_lookup"},
			wantOwner: []string{"key-1"},
		},
		{
			name:       "limits read error fails open",
			who:        Caller{Subject: "alice"},
			limitsErr:  errors.New("limits.json: bad JSON"),
			spent:      map[string]limits.Amount{"alice": amt(t, "100")},
			want:       Decision{FailOpen: "limits"},
			wantLimits: 1,
		},
		{
			// Spend is never attributed to "", so the call is admitted
			// even under a $0 default; no limits or spend are read.
			name: "no subject and no client id fails open",
			who:  Caller{Groups: []string{"/org/team-a"}},
			set: limits.Set{
				Default: &limits.Entry{Kind: limits.KindDefault, Limit: &zero},
			},
			want: Decision{FailOpen: "no_subject"},
		},
		{
			name:       "before the first refresh fails open",
			who:        Caller{Subject: "alice"},
			set:        set,
			notLoaded:  true,
			want:       Decision{FailOpen: "spend_not_loaded", Limit: ptr(ten)},
			wantSpend:  []string{"alice"},
			wantLimits: 1,
		},
		{
			name:       "before the first refresh fails open even with no limit",
			who:        Caller{Subject: "erin"},
			set:        limits.Set{},
			notLoaded:  true,
			want:       Decision{FailOpen: "spend_not_loaded"},
			wantSpend:  []string{"erin"},
			wantLimits: 1,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			lim := &fakeLimits{set: tt.set, err: tt.limitsErr}
			own := &fakeOwners{answers: tt.owners}
			sp := &fakeSpend{by: tt.spent, age: tt.age, loaded: !tt.notLoaded}
			c := &Checker{Limits: lim, Spend: sp, Owners: own, Form: oidc.GroupFormPath}

			got := c.Decide(context.Background(), tt.who)

			if got.Refuse != tt.want.Refuse || got.FailOpen != tt.want.FailOpen {
				t.Errorf("Refuse, FailOpen = %v, %q; want %v, %q", got.Refuse, got.FailOpen, tt.want.Refuse, tt.want.FailOpen)
			}
			if got.Spent.Cmp(tt.want.Spent) != 0 {
				t.Errorf("Spent = %s, want %s", got.Spent, tt.want.Spent)
			}
			switch {
			case (got.Limit == nil) != (tt.want.Limit == nil):
				t.Errorf("Limit = %v, want %v", got.Limit, tt.want.Limit)
			case got.Limit != nil && got.Limit.Cmp(*tt.want.Limit) != 0:
				t.Errorf("Limit = %s, want %s", got.Limit, tt.want.Limit)
			}
			if !equalStrings(own.asked, tt.wantOwner) {
				t.Errorf("owner lookups = %q, want %q", own.asked, tt.wantOwner)
			}
			if !equalStrings(sp.asked, tt.wantSpend) {
				t.Errorf("spend reads = %q, want %q", sp.asked, tt.wantSpend)
			}
			if lim.calls != tt.wantLimits {
				t.Errorf("limits reads = %d, want %d", lim.calls, tt.wantLimits)
			}
		})
	}
}

func equalStrings(a, b []string) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i] != b[i] {
			return false
		}
	}
	return true
}

// countingCosts is OpenMeter behind the real spend cache: one priced
// feature, every call counted, failing once err is set.
type countingCosts struct {
	mu    sync.Mutex
	by    map[string]limits.Amount
	err   error
	calls int
}

func (c *countingCosts) Features(context.Context) ([]spend.Feature, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	if c.err != nil {
		return nil, c.err
	}
	return []spend.Feature{{ID: "tokens", Priced: true}}, nil
}

func (c *countingCosts) BySubject(context.Context, string, time.Time, time.Time) (map[string]limits.Amount, error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.calls++
	if c.err != nil {
		return nil, c.err
	}
	out := make(map[string]limits.Amount, len(c.by))
	for k, v := range c.by {
		out[k] = v
	}
	return out, nil
}

func (c *countingCosts) count() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.calls
}

// TestDecideWithSpendCache runs Decide over the real background cache:
// Decide never reaches OpenMeter, and once OpenMeter goes down the last
// totals keep an over-limit person refused and let one under it pass.
func TestDecideWithSpendCache(t *testing.T) {
	ten := amt(t, "10")
	set := limits.Set{Default: &limits.Entry{Kind: limits.KindDefault, Limit: &ten}}

	tests := []struct {
		name        string
		who         Caller
		outage      bool
		wantRefuse  bool
		wantFailure string
	}{
		{name: "over, OpenMeter up", who: Caller{Subject: "over"}, wantRefuse: true},
		{name: "under, OpenMeter up", who: Caller{Subject: "under"}},
		{name: "over, OpenMeter down", who: Caller{Subject: "over"}, outage: true, wantRefuse: true},
		{name: "under, OpenMeter down", who: Caller{Subject: "under"}, outage: true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			synctest.Test(t, func(t *testing.T) {
				costs := &countingCosts{by: map[string]limits.Amount{
					"over":  amt(t, "10.01"),
					"under": amt(t, "9.99"),
				}}
				cache := &spendcache.Cache{Costs: costs, Every: time.Minute}
				ctx, cancel := context.WithCancel(context.Background())
				defer cancel()
				go cache.Run(ctx)
				synctest.Wait()

				if tt.outage {
					costs.mu.Lock()
					costs.err = errors.New("openmeter: 503")
					costs.mu.Unlock()
					time.Sleep(3 * time.Hour) // many failed refreshes
					synctest.Wait()
				}

				c := &Checker{Limits: &fakeLimits{set: set}, Spend: cache, Owners: &fakeOwners{}, Form: oidc.GroupFormPath}
				before := costs.count()
				got := c.Decide(context.Background(), tt.who)
				if after := costs.count(); after != before {
					t.Errorf("Decide made %d OpenMeter calls, want 0", after-before)
				}
				if got.Refuse != tt.wantRefuse || got.FailOpen != tt.wantFailure {
					t.Errorf("Refuse, FailOpen = %v, %q; want %v, %q", got.Refuse, got.FailOpen, tt.wantRefuse, tt.wantFailure)
				}
				cancel()
				synctest.Wait()
			})
		})
	}
}

func TestGroupsMaxAge(t *testing.T) {
	if GroupsMaxAge != 7*24*time.Hour {
		t.Fatalf("GroupsMaxAge = %v, want 7 days", GroupsMaxAge)
	}
}
