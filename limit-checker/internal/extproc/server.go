// Package extproc is the limit checker's Envoy external processor (contract
// P11). Envoy sends it the request headers of each model call (the
// extension policy's processingMode is request headers only); it answers
// with "continue", or with the spend-limit refusal: 429, header
// `x-llm-limit: exceeded`, an OpenAI error body with
// `type: "spend_limit_exceeded"`, and no Retry-After.
package extproc

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"io"
	"log/slog"
	"strings"

	corev3 "github.com/envoyproxy/go-control-plane/envoy/config/core/v3"
	extprocv3 "github.com/envoyproxy/go-control-plane/envoy/service/ext_proc/v3"
	typev3 "github.com/envoyproxy/go-control-plane/envoy/type/v3"
	"go.opentelemetry.io/otel/attribute"
	"go.opentelemetry.io/otel/codes"
	"go.opentelemetry.io/otel/propagation"
	"go.opentelemetry.io/otel/trace"
	grpccodes "google.golang.org/grpc/codes"
	"google.golang.org/grpc/status"

	"github.com/nebari-dev/llm-serving-pack/limit-checker/internal/check"
)

// Request headers the gateway sets once a caller is authenticated (contract
// C2); it removes any value a caller sent before a filter runs.
const (
	HeaderSubject  = "x-auth-subject"  // the token's sub, internal endpoint
	HeaderGroups   = "x-auth-groups"   // the token's groups, internal endpoint
	HeaderClientID = "x-llm-client-id" // the API key's client id, external endpoint
)

// The route attribute (contract P11). The extension policy asks Envoy for
// xds.route_name (processingMode.request.attributes); Envoy sends it in
// ProcessingRequest.attributes under its ext_proc filter name.
const (
	AttributesKey = "envoy.filters.http.ext_proc"
	AttrRouteName = "xds.route_name"
)

// The refusal (contract P11).
const (
	HeaderLimit    = "x-llm-limit"
	LimitExceeded  = "exceeded"
	ErrorType      = "spend_limit_exceeded"
	refusalMessage = "You have reached your model spend limit for this month."
)

// refusalBody is the OpenAI error body of the refusal. It is the same for
// every caller, so it is built once.
var refusalBody = func() []byte {
	b, err := json.Marshal(map[string]any{"error": map[string]any{
		"message": refusalMessage,
		"type":    ErrorType,
		"param":   nil,
		"code":    ErrorType,
	}})
	if err != nil {
		panic(err)
	}
	return b
}()

// Server implements Envoy's ExternalProcessorServer over a check.Checker.
type Server struct {
	extprocv3.UnimplementedExternalProcessorServer

	checker *check.Checker
	metrics *Metrics
}

// NewServer returns a Server that decides each call with c and records it in
// m. A nil m records nothing.
func NewServer(c *check.Checker, m *Metrics) *Server {
	if m == nil {
		m, _ = NewMetrics(nil, nil, nil) // the no-op providers never fail
	}
	return &Server{checker: c, metrics: m}
}

// Process answers each message of one HTTP request's stream. Only request
// headers are decided; any other message is answered "continue" unchanged.
func (s *Server) Process(stream extprocv3.ExternalProcessor_ProcessServer) error {
	ctx := stream.Context()
	for {
		req, err := stream.Recv()
		if errors.Is(err, io.EOF) || status.Code(err) == grpccodes.Canceled {
			return nil
		}
		if err != nil {
			return err
		}
		resp, err := s.answer(ctx, req)
		if err != nil {
			return err
		}
		if err := stream.Send(resp); err != nil {
			return err
		}
	}
}

func (s *Server) answer(ctx context.Context, req *extprocv3.ProcessingRequest) (*extprocv3.ProcessingResponse, error) {
	switch r := req.GetRequest().(type) {
	case *extprocv3.ProcessingRequest_RequestHeaders:
		return s.check(ctx, r.RequestHeaders.GetHeaders(), routeName(req)), nil
	case *extprocv3.ProcessingRequest_RequestBody:
		return &extprocv3.ProcessingResponse{Response: &extprocv3.ProcessingResponse_RequestBody{RequestBody: &extprocv3.BodyResponse{}}}, nil
	case *extprocv3.ProcessingRequest_RequestTrailers:
		return &extprocv3.ProcessingResponse{Response: &extprocv3.ProcessingResponse_RequestTrailers{RequestTrailers: &extprocv3.TrailersResponse{}}}, nil
	case *extprocv3.ProcessingRequest_ResponseHeaders:
		return &extprocv3.ProcessingResponse{Response: &extprocv3.ProcessingResponse_ResponseHeaders{ResponseHeaders: &extprocv3.HeadersResponse{}}}, nil
	case *extprocv3.ProcessingRequest_ResponseBody:
		return &extprocv3.ProcessingResponse{Response: &extprocv3.ProcessingResponse_ResponseBody{ResponseBody: &extprocv3.BodyResponse{}}}, nil
	case *extprocv3.ProcessingRequest_ResponseTrailers:
		return &extprocv3.ProcessingResponse{Response: &extprocv3.ProcessingResponse_ResponseTrailers{ResponseTrailers: &extprocv3.TrailersResponse{}}}, nil
	default:
		return nil, status.Errorf(grpccodes.InvalidArgument, "unexpected processing request %T", r)
	}
}

// check decides one call from its request headers and route name, in one
// span.
func (s *Server) check(ctx context.Context, hm *corev3.HeaderMap, route string) *extprocv3.ProcessingResponse {
	if log := slog.Default(); log.Enabled(ctx, slog.LevelDebug) {
		log.DebugContext(ctx, "limit check", "route", route, "headers", headerNames(hm))
	}
	h := headerValues(hm)

	// Continue the request's trace when Envoy forwards a traceparent.
	ctx = propagation.TraceContext{}.Extract(ctx, propagation.MapCarrier(h))
	ctx, span := s.metrics.tracer.Start(ctx, SpanCheck, trace.WithSpanKind(trace.SpanKindServer))
	defer span.End()

	var d check.Decision
	who, kind, ok := caller(h, route)
	if ok {
		d = s.checker.Decide(ctx, who) // Decide logs a fail-open itself
	} else {
		slog.Default().WarnContext(ctx, "limit check failed open", "reason", check.ReasonNoRoute, "route", route)
		d = check.Decision{FailOpen: check.ReasonNoRoute}
	}

	span.SetAttributes(attribute.String(AttrSpanCaller, kind), attribute.Bool(AttrSpanRefused, d.Refuse))
	if d.FailOpen != "" {
		span.SetAttributes(attribute.String(AttrSpanReason, d.FailOpen))
		span.SetStatus(codes.Error, "failed open")
	}
	s.metrics.record(ctx, d.Refuse, d.FailOpen)

	if d.Refuse {
		return refusal()
	}
	return &extprocv3.ProcessingResponse{Response: &extprocv3.ProcessingResponse_RequestHeaders{RequestHeaders: &extprocv3.HeadersResponse{}}}
}

// caller reads the identity headers of the route's endpoint, chosen from
// the route name as the usage collector does: the operator names a model's
// routes <model>-internal and <model>-external. On the internal endpoint
// only x-auth-subject and x-auth-groups (set from the verified token) are
// read; on the external endpoint only x-llm-client-id (set from the verified
// API key). The other endpoint's headers can only be ones the caller sent,
// so they are ignored even when the listener does not strip them. kind is
// "token" or "api_key", for the span. ok is false when the route name names
// neither endpoint.
func caller(h map[string]string, route string) (who check.Caller, kind string, ok bool) {
	switch endpoint(route) {
	case "internal":
		return check.Caller{Subject: h[HeaderSubject], Groups: parseGroups(h[HeaderGroups])}, "token", true
	case "external":
		return check.Caller{ClientID: h[HeaderClientID]}, "api_key", true
	default:
		return check.Caller{}, "none", false
	}
}

// endpoint is "internal" or "external" from an Envoy route name of the form
// httproute/<namespace>/<route>/rule/<n>/match/<n>/<host>, by the HTTPRoute
// name's suffix, or "" for any other name.
func endpoint(route string) string {
	parts := strings.Split(route, "/")
	if len(parts) < 3 || parts[0] != "httproute" {
		return ""
	}
	switch name := parts[2]; {
	case strings.HasSuffix(name, "-internal"):
		return "internal"
	case strings.HasSuffix(name, "-external"):
		return "external"
	default:
		return ""
	}
}

// routeName is the xds.route_name attribute Envoy sends under its ext_proc
// filter name, or "" when it sent none.
func routeName(req *extprocv3.ProcessingRequest) string {
	return req.GetAttributes()[AttributesKey].GetFields()[AttrRouteName].GetStringValue()
}

// parseGroups reads x-auth-groups. Envoy Gateway forwards an array claim as
// base64-encoded JSON (["llm-users","team-a"]); a plain comma-separated
// value is also read, as the usage collector does.
func parseGroups(v string) []string {
	v = strings.TrimSpace(v)
	if v == "" {
		return nil
	}
	if raw, err := base64.StdEncoding.DecodeString(v); err == nil {
		var groups []string
		if json.Unmarshal(raw, &groups) == nil {
			return nonEmpty(groups)
		}
	}
	return nonEmpty(strings.Split(v, ","))
}

func nonEmpty(in []string) []string {
	var out []string
	for _, g := range in {
		if g = strings.TrimSpace(g); g != "" {
			out = append(out, g)
		}
	}
	return out
}

// headerValues maps each lower-cased header name to its first value. Envoy
// sends values in raw_value; value is read when raw_value is empty.
func headerValues(hm *corev3.HeaderMap) map[string]string {
	out := make(map[string]string, len(hm.GetHeaders()))
	for _, hv := range hm.GetHeaders() {
		k := strings.ToLower(hv.GetKey())
		if _, seen := out[k]; seen {
			continue
		}
		v := string(hv.GetRawValue())
		if v == "" {
			v = hv.GetValue()
		}
		out[k] = v
	}
	return out
}

// headerNames lists the request's header names, never their values.
func headerNames(hm *corev3.HeaderMap) []string {
	names := make([]string, 0, len(hm.GetHeaders()))
	for _, hv := range hm.GetHeaders() {
		names = append(names, strings.ToLower(hv.GetKey()))
	}
	return names
}

// refusal is the immediate 429. Header values go in raw_value, the only
// field Envoy 1.39 reads from a header mutation.
func refusal() *extprocv3.ProcessingResponse {
	set := func(k, v string) *corev3.HeaderValueOption {
		return &corev3.HeaderValueOption{
			Header:       &corev3.HeaderValue{Key: k, RawValue: []byte(v)},
			AppendAction: corev3.HeaderValueOption_OVERWRITE_IF_EXISTS_OR_ADD,
		}
	}
	return &extprocv3.ProcessingResponse{Response: &extprocv3.ProcessingResponse_ImmediateResponse{
		ImmediateResponse: &extprocv3.ImmediateResponse{
			Status: &typev3.HttpStatus{Code: typev3.StatusCode_TooManyRequests},
			Headers: &extprocv3.HeaderMutation{SetHeaders: []*corev3.HeaderValueOption{
				set(HeaderLimit, LimitExceeded),
				set("content-type", "application/json"),
			}},
			Body:    refusalBody,
			Details: ErrorType, // Envoy's response code details
		},
	}}
}
