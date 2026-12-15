package openmeter_test

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"net"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync/atomic"
	"syscall"
	"testing"
	"time"

	"github.com/nebari-dev/llm-serving-pack/openmeter-setup/internal/openmeter"
	"github.com/nebari-dev/llm-serving-pack/shared/openmeterapi"
)

// configMeters are the chart's two meters, the way its config declares them.
func configMeters() []openmeter.Meter {
	tags := map[string]string{"surface": "$.surface", "agent": "$.agent", "instance": "$.instance", "subject": "$.subject"}
	tokens := map[string]string{"model": "$.model", "model_resource": "$.model_resource", "token_type": "$.token_type",
		"access_path": "$.access_path", "user": "$.user", "team": "$.team", "api_key": "$.api_key"}
	requests := map[string]string{"model": "$.model", "model_resource": "$.model_resource", "usage_reported": "$.usage_reported",
		"response_code": "$.response_code", "access_path": "$.access_path", "user": "$.user", "team": "$.team", "api_key": "$.api_key"}
	maps.Copy(tokens, tags)
	maps.Copy(requests, tags)
	return []openmeter.Meter{
		{Slug: "llm_tokens", Description: "LLM tokens per model and token type", EventType: "llm.tokens", Aggregation: "SUM", ValueProperty: "$.tokens", GroupBy: tokens},
		{Slug: "llm_requests", Description: "LLM requests, including those with no token counts", EventType: "llm.request", Aggregation: "COUNT", GroupBy: requests},
	}
}

// stored is a meter as OpenMeter's GET /api/v1/meters/{slug} answers: m, with
// its groupBy less the keys in drop, then changed by edit.
func stored(m openmeter.Meter, drop []string, edit func(map[string]any)) map[string]any {
	gb := maps.Clone(m.GroupBy)
	for _, k := range drop {
		delete(gb, k)
	}
	out := map[string]any{
		"id": "id-" + m.Slug, "slug": m.Slug, "name": m.Slug, "description": m.Description,
		"eventType": m.EventType, "aggregation": m.Aggregation, "groupBy": gb,
		"annotations": nil, "metadata": nil, "createdAt": "2026-12-10T17:22:59Z", "updatedAt": "2026-12-10T17:22:59Z",
	}
	if m.ValueProperty != "" {
		out["valueProperty"] = m.ValueProperty
	}
	if edit != nil {
		edit(out)
	}
	return out
}

// fakeMeters answers OpenMeter's v1 meter GET and PUT from meters (by slug),
// and records each PUT. status, when set, is the answer to every request.
type fakeMeters struct {
	meters map[string]map[string]any
	status int
	puts   []map[string]any
}

func (f *fakeMeters) server(t *testing.T) *httptest.Server {
	t.Helper()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/v1/meters/{slug}", func(w http.ResponseWriter, r *http.Request) {
		if f.status != 0 {
			http.Error(w, `{"title":"Internal Server Error"}`, f.status)
			return
		}
		m, ok := f.meters[r.PathValue("slug")]
		if !ok {
			http.Error(w, `{"title":"Not Found","detail":"meter not found"}`, http.StatusNotFound)
			return
		}
		writeJSON(w, m)
	})
	mux.HandleFunc("PUT /api/v1/meters/{slug}", func(w http.ResponseWriter, r *http.Request) {
		if f.status != 0 {
			http.Error(w, `{"title":"Internal Server Error"}`, f.status)
			return
		}
		var body map[string]any
		if err := json.NewDecoder(r.Body).Decode(&body); err != nil {
			http.Error(w, err.Error(), http.StatusBadRequest)
			return
		}
		body["_slug"] = r.PathValue("slug")
		f.puts = append(f.puts, body)
		m := f.meters[r.PathValue("slug")]
		m["groupBy"] = body["groupBy"]
		writeJSON(w, m)
	})
	s := httptest.NewServer(mux)
	t.Cleanup(s.Close)
	return s
}

// roundTripFunc is an http.RoundTripper made of a function.
type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestUpdateMeters(t *testing.T) {
	cfg := configMeters()
	tokens, requests := cfg[0], cfg[1]
	newKeys := []string{"surface", "agent", "instance", "subject"}

	// A server that was listening and is gone: connecting is refused, as it
	// is for a Service with no endpoints or an API pod that is restarting.
	closed := httptest.NewServer(http.NotFoundHandler())
	refusedURL := closed.URL
	closed.Close()

	// How long the tests keep retrying a refused connection, and how often.
	retry := openmeter.Retry{For: 300 * time.Millisecond, Every: 10 * time.Millisecond}

	// A pod's resolver config, and a client whose host lookups fail with
	// SERVFAIL, as when the upstream DNS answers the bare name that way.
	const podConf = "search llm.svc.cluster.local svc.cluster.local cluster.local lan\nnameserver 10.96.0.10\noptions ndots:5\n"
	const clusterName = "release-openmeter-api.llm.svc.cluster.local."
	servfail := func(base string) func(*testing.T, string) *openmeter.Client {
		return func(t *testing.T, _ string) *openmeter.Client {
			hc := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
				return nil, &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "server misbehaving", Name: r.URL.Hostname(), IsTemporary: true}}
			})}
			return &openmeter.Client{Client: openmeterapi.New(base, "", hc)}
		}
	}
	nxdomain := &net.DNSError{Err: "no such host", Name: clusterName, IsNotFound: true}
	misbehaving := &net.DNSError{Err: "server misbehaving", Name: clusterName, IsTemporary: true}

	for _, tc := range []struct {
		name string
		// stored are OpenMeter's meters, served by the fake at fakeURL;
		// clientFor, when set, makes the client instead.
		stored    map[string]map[string]any
		status    int
		clientFor func(t *testing.T, fakeURL string) *openmeter.Client
		// retry, when set, replaces the default retry.
		retry *openmeter.Retry
		// resolvConf, when set, is the resolver config (default: no search
		// domain); lookups answers each name the cluster lookup may look up,
		// and every one must be looked up.
		resolvConf string
		lookups    map[string]error
		// want: the result, the PUTs by slug with their groupBy, and words the
		// error must hold (none: no error). wantQuick: it returns well
		// before the retry time is up.
		wantAbsent  bool
		wantRefused bool
		wantQuick   bool
		wantUpdated []string
		wantPuts    map[string]map[string]string
		wantErr     []string
	}{
		{
			name:   "stored equals config: no PUT",
			stored: map[string]map[string]any{"llm_tokens": stored(tokens, nil, nil), "llm_requests": stored(requests, nil, nil)},
		},
		{
			name:        "stored is a strict subset: one PUT with the config's whole groupBy",
			stored:      map[string]map[string]any{"llm_tokens": stored(tokens, newKeys, nil), "llm_requests": stored(requests, nil, nil)},
			wantUpdated: []string{"llm_tokens"},
			wantPuts:    map[string]map[string]string{"llm_tokens": tokens.GroupBy},
		},
		{
			name:        "both stored meters lack the new keys: a PUT each",
			stored:      map[string]map[string]any{"llm_tokens": stored(tokens, newKeys, nil), "llm_requests": stored(requests, newKeys, nil)},
			wantUpdated: []string{"llm_tokens", "llm_requests"},
			wantPuts:    map[string]map[string]string{"llm_tokens": tokens.GroupBy, "llm_requests": requests.GroupBy},
		},
		{
			name: "stored has a key the config lacks: error, and no PUT for any meter",
			stored: map[string]map[string]any{
				"llm_tokens":   stored(tokens, newKeys, func(m map[string]any) { m["groupBy"].(map[string]string)["test_dim"] = "$.test_dim" }),
				"llm_requests": stored(requests, newKeys, nil),
			},
			wantErr: []string{"llm_tokens", "test_dim"},
		},
		{
			name: "stored key with another JSON path: error",
			stored: map[string]map[string]any{
				"llm_tokens":   stored(tokens, nil, func(m map[string]any) { m["groupBy"].(map[string]string)["user"] = "$.username" }),
				"llm_requests": stored(requests, nil, nil),
			},
			wantErr: []string{"llm_tokens", "user", "$.username", "$.user"},
		},
		{
			name: "another aggregation: error",
			stored: map[string]map[string]any{
				"llm_tokens":   stored(tokens, newKeys, nil),
				"llm_requests": stored(requests, newKeys, func(m map[string]any) { m["aggregation"] = "UNIQUE_COUNT" }),
			},
			wantErr: []string{"llm_requests", "aggregation", "UNIQUE_COUNT", "COUNT"},
		},
		{
			name: "another event type: error",
			stored: map[string]map[string]any{
				"llm_tokens":   stored(tokens, nil, func(m map[string]any) { m["eventType"] = "llm.token" }),
				"llm_requests": stored(requests, nil, nil),
			},
			wantErr: []string{"llm_tokens", "event type", "llm.token"},
		},
		{
			name: "another value property: error",
			stored: map[string]map[string]any{
				"llm_tokens":   stored(tokens, nil, func(m map[string]any) { m["valueProperty"] = "$.count" }),
				"llm_requests": stored(requests, nil, nil),
			},
			wantErr: []string{"llm_tokens", "value property", "$.count", "$.tokens"},
		},
		{
			name:    "a value property where the config has none: error",
			stored:  map[string]map[string]any{"llm_tokens": stored(tokens, nil, nil), "llm_requests": stored(requests, nil, func(m map[string]any) { m["valueProperty"] = "$.tokens" })},
			wantErr: []string{"llm_requests", "value property"},
		},
		{
			name:        "meter absent: no PUT, OpenMeter creates it from the config",
			stored:      map[string]map[string]any{"llm_requests": stored(requests, newKeys, nil)},
			wantUpdated: []string{"llm_requests"},
			wantPuts:    map[string]map[string]string{"llm_requests": requests.GroupBy},
		},
		{
			name:   "no meter stored yet: no PUT",
			stored: map[string]map[string]any{},
		},
		{
			name:    "API answers 5xx: error",
			stored:  map[string]map[string]any{"llm_tokens": stored(tokens, newKeys, nil)},
			status:  http.StatusInternalServerError,
			wantErr: []string{"500"},
		},
		{
			name: "refused throughout the retries: nothing checked, nothing PUT, no error",
			clientFor: func(t *testing.T, _ string) *openmeter.Client {
				return openmeter.NewClient(refusedURL, "")
			},
			wantRefused: true,
		},
		{
			name: "refused, with tries further apart than the retry time: gives up at the retry time, inside the caller's deadline",
			clientFor: func(t *testing.T, _ string) *openmeter.Client {
				return openmeter.NewClient(refusedURL, "")
			},
			retry:       &openmeter.Retry{For: 300 * time.Millisecond, Every: time.Minute},
			wantRefused: true,
		},
		{
			name:   "refused, then the API answers: proceeds and PUTs",
			stored: map[string]map[string]any{"llm_tokens": stored(tokens, newKeys, nil), "llm_requests": stored(requests, nil, nil)},
			clientFor: func(t *testing.T, fakeURL string) *openmeter.Client {
				var calls atomic.Int32
				hc := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if calls.Add(1) <= 3 {
						return nil, &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
					}
					return http.DefaultTransport.RoundTrip(r)
				})}
				return &openmeter.Client{Client: openmeterapi.New(fakeURL, "", hc)}
			},
			wantUpdated: []string{"llm_tokens"},
			wantPuts:    map[string]map[string]string{"llm_tokens": tokens.GroupBy},
		},
		{
			name:   "the API answers, then refuses: error, no PUT",
			stored: map[string]map[string]any{"llm_tokens": stored(tokens, newKeys, nil), "llm_requests": stored(requests, newKeys, nil)},
			clientFor: func(t *testing.T, fakeURL string) *openmeter.Client {
				var calls atomic.Int32
				hc := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					if calls.Add(1) > 2 { // the wait's GET and the first meter's GET answer
						return nil, &net.OpError{Op: "dial", Net: "tcp", Err: os.NewSyscallError("connect", syscall.ECONNREFUSED)}
					}
					return http.DefaultTransport.RoundTrip(r)
				})}
				return &openmeter.Client{Client: openmeterapi.New(fakeURL, "", hc)}
			},
			wantErr: []string{"llm_requests", "connection refused"},
		},
		{
			name: "API not installed, no Service: its name does not resolve, nothing to do at once",
			clientFor: func(t *testing.T, _ string) *openmeter.Client {
				hc := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					return nil, &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "no such host", Name: r.URL.Hostname(), IsNotFound: true}}
				})}
				return &openmeter.Client{Client: openmeterapi.New("http://release-openmeter-api", "", hc)}
			},
			wantAbsent: true,
			wantQuick:  true,
		},
		{
			name: "a DNS failure that is not 'no such host': error",
			clientFor: func(t *testing.T, _ string) *openmeter.Client {
				hc := &http.Client{Transport: roundTripFunc(func(r *http.Request) (*http.Response, error) {
					return nil, &net.OpError{Op: "dial", Net: "tcp", Err: &net.DNSError{Err: "server misbehaving", Name: r.URL.Hostname(), IsTemporary: true}}
				})}
				return &openmeter.Client{Client: openmeterapi.New("http://release-openmeter-api", "", hc)}
			},
			wantErr: []string{"server misbehaving"},
		},
		{
			name:       "a DNS failure in a pod, and the cluster name does not exist: API not installed, nothing to do at once",
			clientFor:  servfail("http://release-openmeter-api"),
			resolvConf: podConf,
			lookups:    map[string]error{clusterName: nxdomain},
			wantAbsent: true,
			wantQuick:  true,
		},
		{
			name:       "a DNS failure in a pod, and the cluster name fails too: error",
			clientFor:  servfail("http://release-openmeter-api"),
			resolvConf: podConf,
			lookups:    map[string]error{clusterName: misbehaving},
			wantErr:    []string{"server misbehaving"},
		},
		{
			name:       "a DNS failure in a pod, and the cluster name resolves: error from reading the meter",
			clientFor:  servfail("http://release-openmeter-api"),
			resolvConf: podConf,
			lookups:    map[string]error{clusterName: nil},
			wantErr:    []string{"llm_tokens", "server misbehaving"},
		},
		{
			name:       "a DNS failure outside a pod (no cluster search domain): error, no cluster lookup",
			clientFor:  servfail("http://release-openmeter-api"),
			resolvConf: "search lan\nnameserver 192.168.1.1\n",
			wantErr:    []string{"server misbehaving"},
		},
		{
			name:       "a DNS failure for a host of more than one label: error, no cluster lookup",
			clientFor:  servfail("http://release-openmeter-api.llm"),
			resolvConf: podConf,
			wantErr:    []string{"server misbehaving"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			looked := map[string]bool{}
			openmeter.SetDNS(t, cmp.Or(tc.resolvConf, "nameserver 10.96.0.10\n"), func(_ context.Context, name string) ([]string, error) {
				err, ok := tc.lookups[name]
				if !ok {
					t.Errorf("looked up %q, want no lookup of it", name)
					return nil, &net.DNSError{Err: "unexpected", Name: name}
				}
				looked[name] = true
				if err != nil {
					return nil, err
				}
				return []string{"10.96.12.34"}, nil
			})
			defer func() {
				for name := range tc.lookups {
					if !looked[name] {
						t.Errorf("did not look up %q", name)
					}
				}
			}()
			f := &fakeMeters{meters: tc.stored, status: tc.status}
			fakeURL := f.server(t).URL
			c := openmeter.NewClient(fakeURL, "")
			if tc.clientFor != nil {
				c = tc.clientFor(t, fakeURL)
			}

			r := retry
			if tc.retry != nil {
				r = *tc.retry
			}
			ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
			defer cancel()
			start := time.Now()
			got, err := openmeter.UpdateMeters(ctx, c, cfg, r)
			took := time.Since(start)

			if len(tc.wantErr) > 0 {
				if err == nil {
					t.Fatalf("no error, want one holding %q", tc.wantErr)
				}
				for _, w := range tc.wantErr {
					if !strings.Contains(err.Error(), w) {
						t.Errorf("error %q does not hold %q", err, w)
					}
				}
				if len(f.puts) != 0 {
					t.Errorf("PUTs %+v, want none after an error", f.puts)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if got.APIAbsent != tc.wantAbsent || got.APIRefused != tc.wantRefused {
				t.Errorf("APIAbsent %v APIRefused %v, want %v %v", got.APIAbsent, got.APIRefused, tc.wantAbsent, tc.wantRefused)
			}
			if tc.wantRefused && (took < r.For || took > r.For+time.Second) {
				t.Errorf("gave up after %s, want retries for about %s", took, r.For)
			}
			if tc.wantQuick && took >= retry.For/2 {
				t.Errorf("took %s, want an answer at once, not after retries", took)
			}
			if !reflect.DeepEqual(got.Updated, tc.wantUpdated) {
				t.Errorf("Updated %v, want %v", got.Updated, tc.wantUpdated)
			}
			if len(f.puts) != len(tc.wantPuts) {
				t.Fatalf("%d PUTs %+v, want %d", len(f.puts), f.puts, len(tc.wantPuts))
			}
			for _, p := range f.puts {
				slug := p["_slug"].(string)
				gb := map[string]string{}
				for k, v := range p["groupBy"].(map[string]any) {
					gb[k] = v.(string)
				}
				if !reflect.DeepEqual(gb, tc.wantPuts[slug]) {
					t.Errorf("PUT %s groupBy %v, want %v", slug, gb, tc.wantPuts[slug])
				}
				// The name and description go back as stored.
				if p["name"] != slug || p["description"] != tc.stored[slug]["description"] {
					t.Errorf("PUT %s name %v description %v, want the stored ones", slug, p["name"], p["description"])
				}
			}
		})
	}
}
