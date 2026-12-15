package limits

import (
	"context"
	"net/http"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/identity"
	sharedlimits "github.com/nebari-dev/llm-serving-pack/shared/limits"
	"github.com/nebari-dev/llm-serving-pack/shared/spend"
)

// Refusals counts each person's spend-limit refusals: the requests the limit
// checker refused, which the usage collector records with `limit` set to
// "exceeded" on their llm.request event.
type Refusals interface {
	// BySubject is the count per subject in [from, to). Subjects with none
	// are left out.
	BySubject(ctx context.Context, from, to time.Time) (map[string]int64, error)
}

// Getter is the OpenMeter call OpenMeterRefusals makes;
// *openmeterapi.Client is one.
type Getter interface {
	Get(ctx context.Context, path string, q url.Values, out any) error
}

// OpenMeterRefusals reads refusals from OpenMeter's llm_requests meter,
// which needs the `limit` and `subject` groupBy keys (the chart's
// openmeter.meters.tagDimensions).
type OpenMeterRefusals struct{ OM Getter }

// BySubject queries llm_requests in [from, to), grouped by subject and
// filtered to limit=exceeded, as one total per subject.
func (o OpenMeterRefusals) BySubject(ctx context.Context, from, to time.Time) (map[string]int64, error) {
	var resp struct {
		Data []struct {
			GroupBy map[string]*string `json:"groupBy"`
			Value   float64            `json:"value"`
		} `json:"data"`
	}
	q := url.Values{
		"from":                 {from.UTC().Format(time.RFC3339)},
		"to":                   {to.UTC().Format(time.RFC3339)},
		"groupBy":              {"subject"},
		"filterGroupBy[limit]": {LimitExceeded},
	}
	if err := o.OM.Get(ctx, "/api/v1/meters/llm_requests/query", q, &resp); err != nil {
		return nil, err
	}
	out := map[string]int64{}
	for _, row := range resp.Data {
		s := row.GroupBy["subject"]
		if s == nil || *s == "" || row.Value <= 0 {
			continue
		}
		out[*s] += int64(row.Value)
	}
	return out, nil
}

// LimitExceeded is the value of the checker's x-llm-limit header on a
// refusal, which the usage collector copies into the event's `limit`.
const LimitExceeded = "exceeded"

// WithRefusals makes the people routes count each person's refusals this
// month. Without it they answer refusals as unknown (null).
func (h *Handler) WithRefusals(r Refusals) *Handler {
	h.refusals = r
	return h
}

// personSpend is one row of GET /api/limits/spend.
type personSpend struct {
	Subject  string               `json:"subject"`
	Username string               `json:"username"`
	Spent    sharedlimits.Amount  `json:"spent"`
	Limit    *sharedlimits.Amount `json:"limit"`
	Source   string               `json:"source"`
	Group    string               `json:"group"`
	Over     bool                 `json:"over"`
	// Recorded is false when the key manager has no record of the person's
	// groups, so a group limit that applies to them may be missing.
	Recorded bool `json:"recorded"`
	// Refusals is how many calls the checker refused this month; null when
	// it could not be read.
	Refusals *int64 `json:"refusals"`
}

type peopleAnswer struct {
	PeriodStart time.Time     `json:"periodStart"`
	ResetsAt    time.Time     `json:"resetsAt"`
	Currency    string        `json:"currency"`
	People      []personSpend `json:"people"`
}

// people answers everyone with spend this month or a personal limit, each
// with the limit that applies to them by their recorded groups.
func (h *Handler) people(w http.ResponseWriter, r *http.Request) {
	set, err := h.store.Load(r.Context())
	if err != nil {
		h.logger.Error("reading limits failed", "error", err)
		http.Error(w, "reading limits failed", http.StatusInternalServerError)
		return
	}
	if h.costs == nil {
		http.Error(w, "spend unavailable", http.StatusServiceUnavailable)
		return
	}
	start, end := sharedlimits.Period(h.now())
	ctx, cancel := context.WithTimeout(r.Context(), h.spendTimeout)
	defer cancel()
	all, err := spend.All(ctx, h.costs, start, end)
	if err != nil {
		h.logger.Error("reading spend failed", "error", err)
		http.Error(w, "spend unavailable", http.StatusServiceUnavailable)
		return
	}
	refused := h.readRefusals(ctx, start, end)

	subjects := make(map[string]struct{}, len(all)+len(set.People))
	for s := range all {
		subjects[s] = struct{}{}
	}
	for s := range set.People {
		subjects[s] = struct{}{}
	}
	ans := peopleAnswer{PeriodStart: start, ResetsAt: end, Currency: "USD", People: make([]personSpend, 0, len(subjects))}
	for s := range subjects {
		seen, recorded := h.record(r, s)
		row := h.standing(set, s, seen.Groups, all[s])
		row.Username = seen.Username
		if row.Username == "" {
			row.Username = set.People[s].Name
		}
		row.Recorded = recorded
		row.Refusals = countOf(refused, s)
		ans.People = append(ans.People, row)
	}
	sort.Slice(ans.People, func(i, j int) bool { return ans.People[i].Subject < ans.People[j].Subject })
	writeJSON(w, http.StatusOK, ans)
}

// groupLimit is one stored group limit that applies to the person.
type groupLimit struct {
	Group string               `json:"group"`
	Limit *sharedlimits.Amount `json:"limit"`
}

// personDetail is GET /api/limits/spend/{subject}'s answer.
type personDetail struct {
	personSpend
	PeriodStart time.Time `json:"periodStart"`
	ResetsAt    time.Time `json:"resetsAt"`
	Currency    string    `json:"currency"`
	// Groups are the groups the key manager last saw on the person's token,
	// and GroupsRecordedAt when; null with no record.
	Groups           []string   `json:"groups"`
	GroupsRecordedAt *time.Time `json:"groupsRecordedAt"`
	// The stored limits that could apply: the personal one, each of the
	// person's groups' and the default. Null where none is stored.
	PersonalLimit *defaultRow  `json:"personalLimit"`
	GroupLimits   []groupLimit `json:"groupLimits"`
	DefaultLimit  *defaultRow  `json:"defaultLimit"`
}

// person answers one person's spend this month, the limit that applies and
// why, their recorded groups, and their refusals.
func (h *Handler) person(w http.ResponseWriter, r *http.Request) {
	subject := strings.TrimSpace(r.PathValue("subject"))
	if subject == "" {
		http.Error(w, "bad request: subject is required", http.StatusBadRequest)
		return
	}
	set, err := h.store.Load(r.Context())
	if err != nil {
		h.logger.Error("reading limits failed", "error", err)
		http.Error(w, "reading limits failed", http.StatusInternalServerError)
		return
	}
	if h.costs == nil {
		http.Error(w, "spend unavailable", http.StatusServiceUnavailable)
		return
	}
	start, end := sharedlimits.Period(h.now())
	ctx, cancel := context.WithTimeout(r.Context(), h.spendTimeout)
	defer cancel()
	spent, err := spend.Total(ctx, h.costs, subject, start, end)
	if err != nil {
		h.logger.Error("reading spend failed", "error", err)
		http.Error(w, "spend unavailable", http.StatusServiceUnavailable)
		return
	}
	refused := h.readRefusals(ctx, start, end)

	seen, recorded := h.record(r, subject)
	ans := personDetail{
		personSpend: h.standing(set, subject, seen.Groups, spent),
		PeriodStart: start,
		ResetsAt:    end,
		Currency:    "USD",
		Groups:      []string{},
		GroupLimits: []groupLimit{},
	}
	ans.Username = seen.Username
	if e, ok := set.People[subject]; ok {
		ans.PersonalLimit = &defaultRow{Limit: e.Limit}
		if ans.Username == "" {
			ans.Username = e.Name
		}
	}
	ans.Recorded = recorded
	ans.Refusals = countOf(refused, subject)
	if recorded {
		ans.Groups = append(ans.Groups, seen.Groups...)
		at := seen.RecordedAt
		ans.GroupsRecordedAt = &at
	}
	member := map[string]struct{}{}
	for _, g := range seen.Groups {
		if n := h.form.Normalize(g); n != "" {
			member[n] = struct{}{}
		}
	}
	for key, e := range set.Groups {
		if _, ok := member[h.form.Normalize(key)]; ok {
			ans.GroupLimits = append(ans.GroupLimits, groupLimit{Group: key, Limit: e.Limit})
		}
	}
	sort.Slice(ans.GroupLimits, func(i, j int) bool { return ans.GroupLimits[i].Group < ans.GroupLimits[j].Group })
	if set.Default != nil {
		ans.DefaultLimit = &defaultRow{Limit: set.Default.Limit}
	}
	writeJSON(w, http.StatusOK, ans)
}

// standing is a person's spend against the limit their groups give them.
func (h *Handler) standing(set sharedlimits.Set, subject string, groups []string, spent sharedlimits.Amount) personSpend {
	eff := set.Effective(subject, groups, h.form)
	row := personSpend{Subject: subject, Spent: spent, Limit: eff.Limit, Source: eff.Source, Over: sharedlimits.Over(spent, eff.Limit)}
	if eff.Source == string(sharedlimits.KindGroup) {
		row.Group = eff.Key
	}
	return row
}

// record is the person's identity record. A record that cannot be read is
// treated as missing (and logged), since the rest of the answer still holds.
func (h *Handler) record(r *http.Request, subject string) (identity.Seen, bool) {
	if h.names == nil {
		return identity.Seen{}, false
	}
	seen, ok, err := h.names.Lookup(r.Context(), subject)
	if err != nil {
		h.logger.Warn("reading identity record failed; answering without the person's groups", "error", err)
		return identity.Seen{}, false
	}
	return seen, ok
}

// readRefusals is every refusal count in [start, end), or nil when they are
// not tracked or could not be read (logged).
func (h *Handler) readRefusals(ctx context.Context, start, end time.Time) map[string]int64 {
	if h.refusals == nil {
		return nil
	}
	by, err := h.refusals.BySubject(ctx, start, end)
	if err != nil {
		h.logger.Warn("reading refusals failed; answering them as unknown", "error", err)
		return nil
	}
	return by
}

// countOf is subject's count in by, or nil when by is nil (unknown).
func countOf(by map[string]int64, subject string) *int64 {
	if by == nil {
		return nil
	}
	n := by[subject]
	return &n
}
