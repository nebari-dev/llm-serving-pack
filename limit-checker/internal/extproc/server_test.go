package extproc

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"log/slog"
	"net"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	typev3 "github.com/envoyproxy/go-control-plane/envoy/type/v3"
	"go.opentelemetry.io/otel/attribute"
	sdkmetric "go.opentelemetry.io/otel/sdk/metric"
	"go.opentelemetry.io/otel/sdk/metric/metricdata"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
	"google.golang.org/grpc"
	"google.golang.org/grpc/credentials/insecure"
	"google.golang.org/grpc/test/bufconn"
	"google.golang.org/protobuf/types/known/structpb"

	"github.com/nebari-dev/llm-serving-pack/limit-checker/internal/check"
	"github.com/nebari-dev/llm-serving-pack/shared/limits"
	"github.com/nebari-dev/llm-serving-pack/shared/oidc"
)

func amt(t *testing.T, s string) limits.Amount {
	t.Helper()
	a, err := limits.ParseAmount(s)
	if err != nil {
		t.Fatalf("ParseAmount(%q): %v", s, err)
	}
	return a
}

type fakeLimits struct {
	set limits.Set
	err error
}

func (f *fakeLimits) Current(context.Context) (limits.Set, error) { return f.set, f.err }

type owner struct {
	subject string
	groups  []string
	found   bool
	err     error
}

type fakeOwners struct {
	mu      sync.Mutex
	answers map[string]owner
	asked   []string
}

func (f *fakeOwners) Owner(_ context.Context, clientID string) (string, []string, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.asked = append(f.asked, clientID)
	a := f.answers[clientID]
	return a.subject, a.groups, a.found, a.err
}

func (f *fakeOwners) askedFor() []string {
	f.mu.Lock()
	defer f.mu.Unlock()
	return slices.Clone(f.asked)
}

type fakeSpend struct {
	by     map[string]limits.Amount
	loaded bool
}

func (f *fakeSpend) Spent(subject string) (limits.Amount, time.Duration, bool) {
	if !f.loaded {
		return limits.Amount{}, 0, false
	}
	return f.by[subject], 0, true
}

// harness is a Server behind an in-process gRPC connection, with an
// in-memory metric reader and span recorder.
type harness struct {
	client  extprocv3.ExternalProcessorClient
	reader  *sdkmetric.ManualReader
	spans   *tracetest.SpanRecorder
	owners  *fakeOwners
	limits  *fakeLimits
	spend   *fakeSpend
	metrics *Metrics
	cleanup func()
}

func newHarness(t *testing.T, age SpendAge) *harness {
	t.Helper()
	five, twenty := amt(t, "5"), amt(t, "20")
	h := &harness{
		reader: sdkmetric.NewManualReader(),
		spans:  tracetest.NewSpanRecorder(),
		owners: &fakeOwners{answers: map[string]owner{
			"key-alice": {subject: "alice", found: true},
			"key-bob":   {subject: "bob", groups: []string{"/org/team-a"}, found: true},
			"key-gone":  {found: false},
			"key-err":   {err: errors.New("key-owners lookup: status 503")},
		}},
		limits: &fakeLimits{set: limits.Set{
			Default: &limits.Entry{Kind: limits.KindDefault, Limit: &five},
			Groups: map[string]limits.Entry{
				"/org/team-a": {Kind: limits.KindGroup, Key: "/org/team-a", Limit: &twenty},
			},
		}},
		spend: &fakeSpend{loaded: true, by: map[string]limits.Amount{
			"alice":    amt(t, "6"),
			"bob":      amt(t, "6"),
			"carol":    amt(t, "1"),
			"key-gone": amt(t, "7"),
		}},
	}
	mp := sdkmetric.NewMeterProvider(sdkmetric.WithReader(h.reader))
	tp := sdktrace.NewTracerProvider(sdktrace.WithSpanProcessor(h.spans))
	m, err := NewMetrics(mp, tp, age)
	if err != nil {
		t.Fatal(err)
	}
	h.metrics = m
	c := &check.Checker{Limits: h.limits, Spend: h.spend, Owners: h.owners, Form: oidc.GroupFormPath}

	lis := bufconn.Listen(1 << 20)
	srv := grpc.NewServer()
	extprocv3.RegisterExternalProcessorServer(srv, NewServer(c, m))
	go func() { _ = srv.Serve(lis) }()
	conn, err := grpc.NewClient("passthrough:///bufnet",
		grpc.WithContextDialer(func(ctx context.Context, _ string) (net.Conn, error) { return lis.DialContext(ctx) }),
		grpc.WithTransportCredentials(insecure.NewCredentials()))
	if err != nil {
		t.Fatal(err)
	}
	h.client = extprocv3.NewExternalProcessorClient(conn)
	h.cleanup = func() { _ = conn.Close(); srv.Stop() }
	t.Cleanup(h.cleanup)
	return h
}

// Envoy route names of a model's two routes (httproute/<ns>/<route>/...).
const (
	internalRoute = "httproute/llm/m-internal/rule/0/match/0/llm-internal_example_com"
	externalRoute = "httproute/llm/m-external/rule/0/match/0/llm_example_com"
)

// headers builds a request-headers message as Envoy sends it: lower-case
// names, values in raw_value, and the route name as the xds.route_name
// attribute under the ext_proc filter's name ("" for no attributes).
func headers(route string, kv ...string) *extprocv3.ProcessingRequest {
	hm := &corev3.HeaderMap{}
	for i := 0; i+1 < len(kv); i += 2 {
		hm.Headers = append(hm.Headers, &corev3.HeaderValue{Key: kv[i], RawValue: []byte(kv[i+1])})
	}
	req := &extprocv3.ProcessingRequest{Request: &extprocv3.ProcessingRequest_RequestHeaders{
		RequestHeaders: &extprocv3.HttpHeaders{Headers: hm, EndOfStream: false},
	}}
	if route != "" {
		req.Attributes = routeAttributes(AttributesKey, route)
	}
	return req
}

func routeAttributes(filter, route string) map[string]*structpb.Struct {
	return map[string]*structpb.Struct{filter: {Fields: map[string]*structpb.Value{
		AttrRouteName: structpb.NewStringValue(route),
	}}}
}

// exchange sends each message on one stream and returns the answers.
func (h *harness) exchange(t *testing.T, reqs ...*extprocv3.ProcessingRequest) []*extprocv3.ProcessingResponse {
	t.Helper()
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	stream, err := h.client.Process(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var out []*extprocv3.ProcessingResponse
	for _, r := range reqs {
		if err := stream.Send(r); err != nil {
			t.Fatal(err)
		}
		resp, err := stream.Recv()
		if err != nil {
			t.Fatal(err)
		}
		out = append(out, resp)
	}
	_ = stream.CloseSend()
	return out
}

type counts struct {
	checks, refusals int64
	failOpen         map[string]int64
	spendAge         *float64
}

func (h *harness) counts(t *testing.T) counts {
	t.Helper()
	var rm metricdata.ResourceMetrics
	if err := h.reader.Collect(context.Background(), &rm); err != nil {
		t.Fatal(err)
	}
	c := counts{failOpen: map[string]int64{}}
	for _, sm := range rm.ScopeMetrics {
		for _, m := range sm.Metrics {
			switch d := m.Data.(type) {
			case metricdata.Sum[int64]:
				for _, p := range d.DataPoints {
					switch m.Name {
					case MetricChecks:
						c.checks += p.Value
					case MetricRefusals:
						c.refusals += p.Value
					case MetricFailOpen:
						r, _ := p.Attributes.Value(attribute.Key(AttrReason))
						c.failOpen[r.AsString()] += p.Value
					}
				}
			case metricdata.Gauge[float64]:
				if m.Name == MetricSpendAge && len(d.DataPoints) > 0 {
					v := d.DataPoints[0].Value
					c.spendAge = &v
				}
			}
		}
	}
	return c
}

func groupsB64(groups ...string) string {
	b, _ := json.Marshal(groups)
	return base64.StdEncoding.EncodeToString(b)
}

// The spec's test row "Envoy to the checker": headers only, the 429 shape,
// token and API-key identity.
func TestProcessRequestHeaders(t *testing.T) {
	tests := []struct {
		name        string
		req         *extprocv3.ProcessingRequest
		wantRefuse  bool
		wantReason  string
		wantAsked   []string
		spendNotYet bool
	}{
		// Internal endpoint: the token's subject and groups decide.
		{name: "token caller under the default", req: headers(internalRoute, "x-auth-subject", "carol")},
		{name: "token caller over the default", req: headers(internalRoute, "x-auth-subject", "alice"), wantRefuse: true},
		{name: "token groups as base64 JSON lift the limit", req: headers(internalRoute, "x-auth-subject", "alice", "x-auth-groups", groupsB64("llm-users", "/org/team-a"))},
		{name: "token groups comma separated lift the limit", req: headers(internalRoute, "x-auth-subject", "alice", "x-auth-groups", "llm-users, /org/team-a")},
		{name: "token groups that match no entry", req: headers(internalRoute, "x-auth-subject", "alice", "x-auth-groups", groupsB64("/org/team-a-b")), wantRefuse: true},
		{
			// A client id on the internal endpoint can only be one the
			// caller sent: it is ignored and never looked up. carol is
			// under; the key's owner (alice) is over.
			name: "internal: forged client id beside the token is ignored",
			req:  headers(internalRoute, "x-auth-subject", "carol", "x-llm-client-id", "key-alice"),
		},
		{name: "internal: forged client id does not lift an over-limit token", req: headers(internalRoute, "x-auth-subject", "alice", "x-llm-client-id", "key-bob"), wantRefuse: true},
		{name: "internal: forged client id alone is no subject", req: headers(internalRoute, "x-llm-client-id", "key-alice"), wantReason: check.ReasonNoSubject},
		{name: "internal: no identity fails open", req: headers(internalRoute, "content-type", "application/json"), wantReason: check.ReasonNoSubject},
		{name: "internal: spend not loaded fails open", req: headers(internalRoute, "x-auth-subject", "alice"), spendNotYet: true, wantReason: check.ReasonSpendNotLoaded},

		// External endpoint: the API key's owner decides.
		{name: "api key limited as its owner", req: headers(externalRoute, "x-llm-client-id", "key-alice"), wantRefuse: true, wantAsked: []string{"key-alice"}},
		{name: "api key with the owner's current groups", req: headers(externalRoute, "x-llm-client-id", "key-bob"), wantAsked: []string{"key-bob"}},
		{name: "unknown key is its own subject", req: headers(externalRoute, "x-llm-client-id", "key-gone"), wantRefuse: true, wantAsked: []string{"key-gone"}},
		{name: "owner lookup error fails open", req: headers(externalRoute, "x-llm-client-id", "key-err"), wantReason: check.ReasonOwnerLookup, wantAsked: []string{"key-err"}},
		{
			// x-auth-* on the external endpoint can only be what the caller
			// sent: a forged under-limit subject does not lift the key's
			// owner (alice, over).
			name: "external: forged subject beside the key is ignored", wantRefuse: true, wantAsked: []string{"key-alice"},
			req: headers(externalRoute, "x-llm-client-id", "key-alice", "x-auth-subject", "carol", "x-auth-groups", groupsB64("/org/team-a")),
		},
		{
			name: "external: forged over-limit subject does not refuse the key", wantAsked: []string{"key-bob"},
			req: headers(externalRoute, "x-llm-client-id", "key-bob", "x-auth-subject", "alice"),
		},
		{name: "external: forged subject alone is no subject", req: headers(externalRoute, "x-auth-subject", "alice"), wantReason: check.ReasonNoSubject},

		// The route decides the path; without a known one the call passes.
		{name: "no route attribute fails open", req: headers("", "x-auth-subject", "alice"), wantReason: check.ReasonNoRoute},
		{name: "route with another suffix fails open", req: headers("httproute/llm/console/rule/0/match/0/x", "x-auth-subject", "alice"), wantReason: check.ReasonNoRoute},
		{name: "route name not of an HTTPRoute fails open", req: headers("m-internal", "x-auth-subject", "alice"), wantReason: check.ReasonNoRoute},
		{
			name: "route attribute under another filter fails open", wantReason: check.ReasonNoRoute,
			req: func() *extprocv3.ProcessingRequest {
				r := headers("", "x-auth-subject", "alice")
				r.Attributes = routeAttributes("envoy.filters.http.ext_proc/other", internalRoute)
				return r
			}(),
		},
		{
			name: "value instead of raw_value is read",
			req: func() *extprocv3.ProcessingRequest {
				r := headers(internalRoute)
				r.GetRequestHeaders().Headers.Headers = []*corev3.HeaderValue{{Key: "x-auth-subject", Value: "alice"}}
				return r
			}(),
			wantRefuse: true,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t, nil)
			h.spend.loaded = !tt.spendNotYet
			resp := h.exchange(t, tt.req)[0]

			if tt.wantRefuse {
				assertRefusal(t, resp)
			} else if _, ok := resp.Response.(*extprocv3.ProcessingResponse_RequestHeaders); !ok {
				t.Fatalf("response = %T, want a request-headers continue", resp.Response)
			} else if cr := resp.GetRequestHeaders().GetResponse(); cr != nil && (cr.Status != extprocv3.CommonResponse_CONTINUE || cr.HeaderMutation != nil || cr.BodyMutation != nil) {
				t.Errorf("continue response changes the request: %v", cr)
			}

			if got := h.owners.askedFor(); !slices.Equal(got, tt.wantAsked) {
				t.Errorf("owners asked for %v, want %v", got, tt.wantAsked)
			}
			c := h.counts(t)
			wantRefusals := int64(0)
			if tt.wantRefuse {
				wantRefusals = 1
			}
			wantFailOpen := map[string]int64{}
			if tt.wantReason != "" {
				wantFailOpen[tt.wantReason] = 1
			}
			if c.checks != 1 || c.refusals != wantRefusals || !mapsEqual(c.failOpen, wantFailOpen) {
				t.Errorf("counters: checks %d refusals %d fail_open %v; want 1, %d, %v", c.checks, c.refusals, c.failOpen, wantRefusals, wantFailOpen)
			}
			if n := len(h.spans.Ended()); n != 1 {
				t.Errorf("spans = %d, want 1", n)
			}
		})
	}
}

func mapsEqual(a, b map[string]int64) bool {
	if len(a) != len(b) {
		return false
	}
	for k, v := range a {
		if b[k] != v {
			return false
		}
	}
	return true
}

func assertRefusal(t *testing.T, resp *extprocv3.ProcessingResponse) {
	t.Helper()
	ir := resp.GetImmediateResponse()
	if ir == nil {
		t.Fatalf("response = %T, want an immediate response", resp.Response)
	}
	if ir.GetStatus().GetCode() != typev3.StatusCode_TooManyRequests {
		t.Errorf("status = %v, want 429", ir.GetStatus().GetCode())
	}
	got := map[string]string{}
	for _, o := range ir.GetHeaders().GetSetHeaders() {
		// Envoy 1.39 reads only raw_value from a header mutation
		// (source/extensions/filters/http/ext_proc/mutation_utils.cc:204).
		got[strings.ToLower(o.GetHeader().GetKey())] = string(o.GetHeader().GetRawValue())
	}
	if got["x-llm-limit"] != "exceeded" {
		t.Errorf("x-llm-limit = %q, want exceeded (headers %v)", got["x-llm-limit"], got)
	}
	if got["content-type"] != "application/json" {
		t.Errorf("content-type = %q, want application/json", got["content-type"])
	}
	if _, ok := got["retry-after"]; ok {
		t.Error("refusal carries Retry-After")
	}
	var body struct {
		Error struct {
			Message string  `json:"message"`
			Type    string  `json:"type"`
			Code    *string `json:"code"`
		} `json:"error"`
	}
	if err := json.Unmarshal(ir.GetBody(), &body); err != nil {
		t.Fatalf("body %q: %v", ir.GetBody(), err)
	}
	if body.Error.Type != "spend_limit_exceeded" || body.Error.Message == "" {
		t.Errorf("body = %s, want an OpenAI error with type spend_limit_exceeded", ir.GetBody())
	}
}

// Messages other than request headers are not expected (the policy sends
// request headers only) and are passed on unchanged.
func TestProcessOtherMessages(t *testing.T) {
	tests := []struct {
		name string
		req  *extprocv3.ProcessingRequest
		want func(*extprocv3.ProcessingResponse) bool
	}{
		{name: "request body", req: &extprocv3.ProcessingRequest{Request: &extprocv3.ProcessingRequest_RequestBody{RequestBody: &extprocv3.HttpBody{}}},
			want: func(r *extprocv3.ProcessingResponse) bool { return r.GetRequestBody() != nil }},
		{name: "request trailers", req: &extprocv3.ProcessingRequest{Request: &extprocv3.ProcessingRequest_RequestTrailers{RequestTrailers: &extprocv3.HttpTrailers{}}},
			want: func(r *extprocv3.ProcessingResponse) bool { return r.GetRequestTrailers() != nil }},
		{name: "response headers", req: &extprocv3.ProcessingRequest{Request: &extprocv3.ProcessingRequest_ResponseHeaders{ResponseHeaders: &extprocv3.HttpHeaders{}}},
			want: func(r *extprocv3.ProcessingResponse) bool { return r.GetResponseHeaders() != nil }},
		{name: "response body", req: &extprocv3.ProcessingRequest{Request: &extprocv3.ProcessingRequest_ResponseBody{ResponseBody: &extprocv3.HttpBody{}}},
			want: func(r *extprocv3.ProcessingResponse) bool { return r.GetResponseBody() != nil }},
		{name: "response trailers", req: &extprocv3.ProcessingRequest{Request: &extprocv3.ProcessingRequest_ResponseTrailers{ResponseTrailers: &extprocv3.HttpTrailers{}}},
			want: func(r *extprocv3.ProcessingResponse) bool { return r.GetResponseTrailers() != nil }},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t, nil)
			resp := h.exchange(t, tt.req)[0]
			if !tt.want(resp) {
				t.Errorf("response = %T", resp.Response)
			}
			if c := h.counts(t); c.checks != 0 {
				t.Errorf("checks = %d, want 0", c.checks)
			}
		})
	}
}

// One span per check, continuing the request's trace when Envoy forwards a
// traceparent, and the spend_age gauge.
func TestTelemetry(t *testing.T) {
	const traceID = "4bf92f3577b34da6a3ce929d0e0e4736"
	tests := []struct {
		name      string
		age       SpendAge
		reqs      []*extprocv3.ProcessingRequest
		wantSpans int
		wantAge   *float64
		wantTrace string
	}{
		{
			name:      "two checks on one stream are two spans",
			age:       func() (time.Duration, bool) { return 90 * time.Second, true },
			reqs:      []*extprocv3.ProcessingRequest{headers(internalRoute, "x-auth-subject", "carol"), headers(internalRoute, "x-auth-subject", "alice")},
			wantSpans: 2,
			wantAge:   ptrF(90),
		},
		{
			name:      "spend never loaded reports no age",
			age:       func() (time.Duration, bool) { return 0, false },
			reqs:      []*extprocv3.ProcessingRequest{headers(internalRoute, "x-auth-subject", "carol")},
			wantSpans: 1,
		},
		{
			name:      "the span continues the request's trace",
			reqs:      []*extprocv3.ProcessingRequest{headers(internalRoute, "x-auth-subject", "carol", "traceparent", "00-"+traceID+"-00f067aa0ba902b7-01")},
			wantSpans: 1,
			wantTrace: traceID,
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			h := newHarness(t, tt.age)
			h.exchange(t, tt.reqs...)
			spans := h.spans.Ended()
			if len(spans) != tt.wantSpans {
				t.Fatalf("spans = %d, want %d", len(spans), tt.wantSpans)
			}
			for _, s := range spans {
				if s.Name() != SpanCheck {
					t.Errorf("span name = %q, want %q", s.Name(), SpanCheck)
				}
				for _, a := range s.Attributes() {
					if strings.Contains(a.Value.Emit(), "carol") || strings.Contains(a.Value.Emit(), "alice") {
						t.Errorf("span attribute %s carries the caller: %s", a.Key, a.Value.Emit())
					}
				}
			}
			if tt.wantTrace != "" && spans[0].SpanContext().TraceID().String() != tt.wantTrace {
				t.Errorf("trace id = %s, want %s", spans[0].SpanContext().TraceID(), tt.wantTrace)
			}
			c := h.counts(t)
			switch {
			case tt.wantAge == nil && c.spendAge != nil:
				t.Errorf("spend_age = %v, want none", *c.spendAge)
			case tt.wantAge != nil && (c.spendAge == nil || *c.spendAge != *tt.wantAge):
				t.Errorf("spend_age = %v, want %v", c.spendAge, *tt.wantAge)
			}
		})
	}
}

func ptrF(f float64) *float64 { return &f }

// Status counts what the checker decided, as the OTel counters do.
func TestStatusCountsDecisions(t *testing.T) {
	h := newHarness(t, func() (time.Duration, bool) { return 4 * time.Second, true })
	h.exchange(t,
		headers(internalRoute, "x-auth-subject", "carol"),    // allowed
		headers(internalRoute, "x-auth-subject", "alice"),    // over the default: refused
		headers(externalRoute, "x-llm-client-id", "key-err"), // owner lookup fails open
		headers("", "x-auth-subject", "carol"),               // no route fails open
	)
	st := h.metrics.Status()
	if st.Checks != 4 || st.Refusals != 1 {
		t.Errorf("checks, refusals = %d, %d; want 4, 1", st.Checks, st.Refusals)
	}
	want := map[string]int64{check.ReasonOwnerLookup: 1, check.ReasonNoRoute: 1}
	if len(st.FailOpen) != len(want) || st.FailOpen[check.ReasonOwnerLookup] != 1 || st.FailOpen[check.ReasonNoRoute] != 1 {
		t.Errorf("failOpen = %v, want %v", st.FailOpen, want)
	}
	if st.SpendAgeSeconds == nil || *st.SpendAgeSeconds != 4 {
		t.Errorf("spendAgeSeconds = %v, want 4", st.SpendAgeSeconds)
	}
	if st.StartedAt.IsZero() {
		t.Error("startedAt is zero")
	}
	// The answer is a copy: later checks don't change it.
	st.FailOpen["limits"] = 9
	if h.metrics.Status().FailOpen["limits"] != 0 {
		t.Error("Status shares its map with the counters")
	}
}

// At debug level each check logs the request's header names, never their
// values.
func TestDebugLogsHeaderNamesOnly(t *testing.T) {
	tests := []struct {
		name     string
		level    slog.Level
		wantLine bool
	}{
		{name: "debug", level: slog.LevelDebug, wantLine: true},
		{name: "info", level: slog.LevelInfo},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			var buf bytes.Buffer
			prev := slog.Default()
			slog.SetDefault(slog.New(slog.NewTextHandler(&buf, &slog.HandlerOptions{Level: tt.level})))
			t.Cleanup(func() { slog.SetDefault(prev) })

			h := newHarness(t, nil)
			h.exchange(t, headers(internalRoute, "x-auth-subject", "sub-secret-value", "x-auth-groups", "grp-secret-value", "authorization", "Bearer tok-secret-value"))
			out := buf.String()
			if strings.Contains(out, "secret-value") {
				t.Errorf("log carries a header value: %s", out)
			}
			got := strings.Contains(out, "x-auth-subject") && strings.Contains(out, "x-auth-groups") && strings.Contains(out, "authorization")
			if got != tt.wantLine {
				t.Errorf("header names logged = %v, want %v: %s", got, tt.wantLine, out)
			}
		})
	}
}

func TestGroupsHeader(t *testing.T) {
	tests := []struct {
		name string
		in   string
		want []string
	}{
		{name: "empty", in: "", want: nil},
		{name: "base64 JSON array", in: groupsB64("/llm", "/org/team-b"), want: []string{"/llm", "/org/team-b"}},
		{name: "comma separated", in: " team-a ,team-b,, ", want: []string{"team-a", "team-b"}},
		{name: "one plain group that is valid base64", in: "llm1", want: []string{"llm1"}},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := parseGroups(tt.in); !slices.Equal(got, tt.want) {
				t.Errorf("parseGroups(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}
