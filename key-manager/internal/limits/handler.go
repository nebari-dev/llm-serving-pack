package limits

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"sort"
	"strings"
	"time"

	"go.opentelemetry.io/otel"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	semconv "go.opentelemetry.io/otel/semconv/v1.40.0"
	"go.opentelemetry.io/otel/trace"

	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/api"
	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/identity"
	sharedlimits "github.com/nebari-dev/llm-serving-pack/shared/limits"
	"github.com/nebari-dev/llm-serving-pack/shared/oidc"
	"github.com/nebari-dev/llm-serving-pack/shared/spend"
)

// tracerName names the tracer of the limits API's spans.
const tracerName = "github.com/nebari-dev/llm-serving-pack/key-manager/internal/limits"

// maxBody caps a PUT body; a limit entry is a few hundred bytes.
const maxBody = 64 << 10

// spendTimeout bounds reading the caller's spend from OpenMeter, below the
// key manager's 30s WriteTimeout, so a slow OpenMeter is answered 503 rather
// than cut off with no answer.
const spendTimeout = 20 * time.Second

// Handler serves the limits API (contract P8): GET /api/limits/me for anyone
// signed in, and the admin routes for a person in one of the admin groups.
// It is registered only when limits are enabled; the routes must sit behind
// api.AuthMiddleware, which puts the caller in the request context.
type Handler struct {
	store  Store
	costs  spend.Costs
	names  identity.Recorder
	admins map[string]struct{} // admin groups, normalised with form
	form   oidc.GroupForm
	now    func() time.Time
	logger *slog.Logger

	spendTimeout time.Duration // bounds spend.Total; spendTimeout by default

	refusals Refusals      // nil: refusals are answered as unknown
	checkers CheckerStatus // nil: GET /api/limits/checkers answers 404
}

// NewHandler returns a Handler. costs nil answers GET /api/limits/me with
// 503 (no OpenMeter configured); names nil shows each person's stored name
// in GET /api/limits. adminGroups and every group a person writes are
// compared and stored in form's normal form, the rule model access uses.
func NewHandler(store Store, costs spend.Costs, names identity.Recorder, adminGroups []string, form oidc.GroupForm, now func() time.Time) *Handler {
	admins := make(map[string]struct{}, len(adminGroups))
	for _, g := range adminGroups {
		if n := form.Normalize(g); n != "" {
			admins[n] = struct{}{}
		}
	}
	return &Handler{store: store, costs: costs, names: names, admins: admins, form: form, now: now, logger: slog.Default(), spendTimeout: spendTimeout}
}

// RegisterRoutes registers the limits API on mux, each route in one span.
func (h *Handler) RegisterRoutes(mux *http.ServeMux) {
	routes := []struct {
		pattern string
		fn      http.HandlerFunc
	}{
		{"GET /api/limits/me", h.me},
		{"GET /api/limits", h.admin(h.list)},
		{"PUT /api/limits/default", h.admin(h.putDefault)},
		{"DELETE /api/limits/default", h.admin(h.deleteDefault)},
		{"PUT /api/limits/groups", h.admin(h.putGroup)},
		{"DELETE /api/limits/groups", h.admin(h.deleteGroup)},
		{"PUT /api/limits/people", h.admin(h.putPerson)},
		{"DELETE /api/limits/people", h.admin(h.deletePerson)},
		{"GET /api/limits/spend", h.admin(h.people)},
		{"GET /api/limits/spend/{subject}", h.admin(h.person)},
		{"GET /api/limits/checkers", h.admin(h.checkerStatus)},
	}
	for _, rt := range routes {
		mux.Handle(rt.pattern, traced(rt.pattern, rt.fn))
	}
}

// meAnswer is GET /api/limits/me's answer.
type meAnswer struct {
	Subject     string               `json:"subject"`
	Spent       sharedlimits.Amount  `json:"spent"`
	Limit       *sharedlimits.Amount `json:"limit"`
	Source      string               `json:"source"`
	Group       string               `json:"group"` // the group whose limit applies; "" unless source is group
	PeriodStart time.Time            `json:"periodStart"`
	ResetsAt    time.Time            `json:"resetsAt"`
	Currency    string               `json:"currency"`
	Over        bool                 `json:"over"`
}

// me answers the caller's spend this calendar month, the limit that applies
// to them (from their token's groups) and when it resets.
func (h *Handler) me(w http.ResponseWriter, r *http.Request) {
	user, ok := api.UserFromContext(r.Context())
	if !ok {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	set, err := h.store.Load(r.Context())
	if err != nil {
		h.logger.Error("reading limits failed", "error", err)
		http.Error(w, "reading limits failed", http.StatusInternalServerError)
		return
	}
	eff := set.Effective(user.Subject, user.Groups, h.form)
	start, end := sharedlimits.Period(h.now())
	if h.costs == nil {
		http.Error(w, "spend unavailable", http.StatusServiceUnavailable)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), h.spendTimeout)
	defer cancel()
	spent, err := spend.Total(ctx, h.costs, user.Subject, start, end)
	if err != nil {
		h.logger.Error("reading spend failed", "error", err)
		http.Error(w, "spend unavailable", http.StatusServiceUnavailable)
		return
	}
	ans := meAnswer{
		Subject:     user.Subject,
		Spent:       spent,
		Limit:       eff.Limit,
		Source:      eff.Source,
		PeriodStart: start,
		ResetsAt:    end,
		Currency:    "USD",
		Over:        sharedlimits.Over(spent, eff.Limit),
	}
	if eff.Source == string(sharedlimits.KindGroup) {
		ans.Group = eff.Key
	}
	writeJSON(w, http.StatusOK, ans)
}

// admin lets next run only for a caller in one of the admin groups.
func (h *Handler) admin(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, ok := api.UserFromContext(r.Context())
		if !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		for _, g := range user.Groups {
			if _, ok := h.admins[h.form.Normalize(g)]; ok {
				next(w, r)
				return
			}
		}
		http.Error(w, "forbidden: not a limits admin", http.StatusForbidden)
	}
}

type defaultRow struct {
	Limit *sharedlimits.Amount `json:"limit"`
}

type groupRow struct {
	Group string               `json:"group"`
	Limit *sharedlimits.Amount `json:"limit"`
}

type personRow struct {
	Subject  string               `json:"subject"`
	Username string               `json:"username"`
	Limit    *sharedlimits.Amount `json:"limit"`
}

type personEntry struct {
	Subject string               `json:"subject"`
	Name    string               `json:"name"`
	Limit   *sharedlimits.Amount `json:"limit"`
}

type listAnswer struct {
	Default *defaultRow `json:"default"` // null: no default stored
	Groups  []groupRow  `json:"groups"`
	People  []personRow `json:"people"`
}

// list answers every stored limit, groups and people sorted by key.
func (h *Handler) list(w http.ResponseWriter, r *http.Request) {
	set, err := h.store.Load(r.Context())
	if err != nil {
		h.logger.Error("reading limits failed", "error", err)
		http.Error(w, "reading limits failed", http.StatusInternalServerError)
		return
	}
	ans := listAnswer{Groups: []groupRow{}, People: []personRow{}}
	if set.Default != nil {
		ans.Default = &defaultRow{Limit: set.Default.Limit}
	}
	for key, e := range set.Groups {
		ans.Groups = append(ans.Groups, groupRow{Group: key, Limit: e.Limit})
	}
	sort.Slice(ans.Groups, func(i, j int) bool { return ans.Groups[i].Group < ans.Groups[j].Group })
	for key, e := range set.People {
		ans.People = append(ans.People, personRow{Subject: key, Username: h.username(r, key, e.Name), Limit: e.Limit})
	}
	sort.Slice(ans.People, func(i, j int) bool { return ans.People[i].Subject < ans.People[j].Subject })
	writeJSON(w, http.StatusOK, ans)
}

// username is the recorded username of subject when there is one, else the
// name stored with the limit. It is for display only, so a record that
// cannot be read falls back to the stored name.
func (h *Handler) username(r *http.Request, subject, stored string) string {
	if h.names == nil {
		return stored
	}
	seen, ok, err := h.names.Lookup(r.Context(), subject)
	if err != nil {
		h.logger.Warn("reading identity record failed; showing the stored name", "error", err)
		return stored
	}
	if ok && seen.Username != "" {
		return seen.Username
	}
	return stored
}

// putBody is a PUT body: {"limit"} with "group" or "subject" and "name" as
// the route needs. Limit stays raw so a missing limit is told from null.
type putBody struct {
	Group   string          `json:"group"`
	Subject string          `json:"subject"`
	Name    string          `json:"name"`
	Limit   json.RawMessage `json:"limit"`
}

// readPut decodes a PUT body and its limit: a decimal string, or null for
// "no limit". A body that is not one JSON object (trailing data included),
// a JSON number, a negative or unparseable amount, or a missing limit is
// answered 400 and ok is false.
func readPut(w http.ResponseWriter, r *http.Request) (b putBody, limit *sharedlimits.Amount, ok bool) {
	dec := json.NewDecoder(http.MaxBytesReader(w, r.Body, maxBody))
	if err := dec.Decode(&b); err != nil {
		http.Error(w, "bad request: invalid JSON body", http.StatusBadRequest)
		return b, nil, false
	}
	if _, err := dec.Token(); !errors.Is(err, io.EOF) {
		http.Error(w, "bad request: trailing data after the JSON body", http.StatusBadRequest)
		return b, nil, false
	}
	raw := bytes.TrimSpace(b.Limit)
	switch {
	case len(raw) == 0:
		http.Error(w, `bad request: limit is required: a decimal string such as "10.50", or null for no limit`, http.StatusBadRequest)
		return b, nil, false
	case string(raw) == "null":
		return b, nil, true
	}
	var a sharedlimits.Amount
	if err := json.Unmarshal(raw, &a); err != nil {
		http.Error(w, `bad request: limit must be a non-negative decimal string such as "10.50", or null for no limit`, http.StatusBadRequest)
		return b, nil, false
	}
	return b, &a, true
}

func (h *Handler) putDefault(w http.ResponseWriter, r *http.Request) {
	_, limit, ok := readPut(w, r)
	if !ok {
		return
	}
	if !h.put(w, r, sharedlimits.Entry{Kind: sharedlimits.KindDefault, Limit: limit}) {
		return
	}
	writeJSON(w, http.StatusOK, defaultRow{Limit: limit})
}

func (h *Handler) putGroup(w http.ResponseWriter, r *http.Request) {
	b, limit, ok := readPut(w, r)
	if !ok {
		return
	}
	group := h.form.Normalize(b.Group)
	if group == "" {
		http.Error(w, "bad request: group is required", http.StatusBadRequest)
		return
	}
	if !h.put(w, r, sharedlimits.Entry{Kind: sharedlimits.KindGroup, Key: group, Limit: limit}) {
		return
	}
	writeJSON(w, http.StatusOK, groupRow{Group: group, Limit: limit})
}

func (h *Handler) putPerson(w http.ResponseWriter, r *http.Request) {
	b, limit, ok := readPut(w, r)
	if !ok {
		return
	}
	subject := strings.TrimSpace(b.Subject)
	if subject == "" {
		http.Error(w, "bad request: subject is required", http.StatusBadRequest)
		return
	}
	name := strings.TrimSpace(b.Name)
	if !h.put(w, r, sharedlimits.Entry{Kind: sharedlimits.KindPerson, Key: subject, Name: name, Limit: limit}) {
		return
	}
	writeJSON(w, http.StatusOK, personEntry{Subject: subject, Name: name, Limit: limit})
}

// put stores e, answering 500 when the store refuses.
func (h *Handler) put(w http.ResponseWriter, r *http.Request, e sharedlimits.Entry) bool {
	if err := h.store.Put(r.Context(), e); err != nil {
		h.logger.Error("writing limit failed", "kind", e.Kind, "error", err)
		http.Error(w, "writing limit failed", http.StatusInternalServerError)
		return false
	}
	return true
}

func (h *Handler) deleteDefault(w http.ResponseWriter, r *http.Request) {
	h.delete(w, r, sharedlimits.KindDefault, "")
}

func (h *Handler) deleteGroup(w http.ResponseWriter, r *http.Request) {
	group := h.form.Normalize(r.URL.Query().Get("group"))
	if group == "" {
		http.Error(w, "bad request: query parameter group is required", http.StatusBadRequest)
		return
	}
	// Also removes an entry stored under another spelling of the group, so
	// one written before a change of the groups claim form can be removed.
	if err := h.store.DeleteGroup(r.Context(), group, h.form); err != nil {
		h.logger.Error("removing limit failed", "kind", sharedlimits.KindGroup, "error", err)
		http.Error(w, "removing limit failed", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func (h *Handler) deletePerson(w http.ResponseWriter, r *http.Request) {
	subject := strings.TrimSpace(r.URL.Query().Get("subject"))
	if subject == "" {
		http.Error(w, "bad request: query parameter subject is required", http.StatusBadRequest)
		return
	}
	h.delete(w, r, sharedlimits.KindPerson, subject)
}

// delete removes one entry and answers 204, whether or not it existed.
func (h *Handler) delete(w http.ResponseWriter, r *http.Request, kind sharedlimits.Kind, key string) {
	if err := h.store.Delete(r.Context(), kind, key); err != nil {
		h.logger.Error("removing limit failed", "kind", kind, "error", err)
		http.Error(w, "removing limit failed", http.StatusInternalServerError)
		return
	}
	w.WriteHeader(http.StatusNoContent)
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(v)
}

// traced runs next in one server span named after route ("GET /api/limits"),
// continuing a trace the caller propagated. The span carries the method,
// route and status only: never the caller, a group or a subject.
func traced(route string, next http.HandlerFunc) http.Handler {
	_, path, _ := strings.Cut(route, " ")
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ctx := otel.GetTextMapPropagator().Extract(r.Context(), propagation.HeaderCarrier(r.Header))
		ctx, span := otel.Tracer(tracerName).Start(ctx, route,
			trace.WithSpanKind(trace.SpanKindServer),
			trace.WithAttributes(semconv.HTTPRequestMethodKey.String(r.Method), semconv.HTTPRoute(path)))
		defer span.End()
		sw := &statusWriter{ResponseWriter: w, status: http.StatusOK}
		next(sw, r.WithContext(ctx))
		span.SetAttributes(semconv.HTTPResponseStatusCode(sw.status))
		if sw.status >= http.StatusInternalServerError {
			span.SetStatus(codes.Error, http.StatusText(sw.status))
		}
	})
}

// statusWriter remembers the status written through it.
type statusWriter struct {
	http.ResponseWriter
	status      int
	wroteHeader bool
}

func (s *statusWriter) WriteHeader(code int) {
	if !s.wroteHeader {
		s.status, s.wroteHeader = code, true
	}
	s.ResponseWriter.WriteHeader(code)
}
