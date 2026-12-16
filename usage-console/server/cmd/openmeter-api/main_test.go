package main

import (
	"context"
	"crypto"
	"crypto/rand"
	"crypto/rsa"
	"crypto/sha256"
	"encoding/base64"
	"encoding/json"
	"math/big"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/nebari-dev/llm-serving-pack/usage-console/server/internal/openmeter"
)

func TestNewIdentityFailsClosed(t *testing.T) {
	for _, tc := range []struct {
		name             string
		issuer, clientID string
		dev              bool
		want             string // "dev", "gateway" or "" for an error
	}{
		{name: "nothing configured", want: ""},
		{name: "issuer without client ID", issuer: "https://kc/realms/nebari", want: ""},
		{name: "dev and issuer both set", issuer: "https://kc/realms/nebari", clientID: "console", dev: true, want: ""},
		{name: "dev mode", dev: true, want: "dev"},
		{name: "issuer and client ID", issuer: "https://kc/realms/nebari", clientID: "console", want: "gateway"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			id, stop, err := newIdentity(tc.issuer, "", "", tc.clientID, "", "", tc.dev)
			if tc.want == "" {
				if err == nil {
					t.Fatalf("got %T, want an error", id)
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			defer stop()
			switch id.(type) {
			case openmeter.DevIdentity:
				if tc.want != "dev" {
					t.Fatalf("got DevIdentity, want %s", tc.want)
				}
			case openmeter.GatewayIdentity:
				if tc.want != "gateway" {
					t.Fatalf("got GatewayIdentity, want %s", tc.want)
				}
			default:
				t.Fatalf("got %T", id)
			}
		})
	}
}

// With a keys URL the console fetches its keys from it and never reads the
// discovery document (on NIC that document names the public jwks_uri, which
// pods may not trust); without one it reads discovery as it always has.
func TestNewIdentityKeysURL(t *testing.T) {
	const (
		issuer   = "https://keycloak.example.com/realms/nebari"
		clientID = "console"
		kid      = "in-cluster-key"
	)
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		name string
		// keysPath, when set, is passed as the keys URL (on the fake server).
		keysPath string
		// discoveryNames is the jwks_uri path the discovery document names.
		discoveryNames string
		wantDiscovery  bool
		wantFetched    string // the path the keys must come from
	}{
		{name: "keys URL set", keysPath: "/in-cluster-certs", discoveryNames: "/unreachable-certs", wantDiscovery: false, wantFetched: "/in-cluster-certs"},
		{name: "keys URL empty", discoveryNames: "/certs", wantDiscovery: true, wantFetched: "/certs"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var discoveryReads atomic.Int32
			var srv *httptest.Server
			hits := map[string]*atomic.Int32{"/certs": {}, "/in-cluster-certs": {}, "/unreachable-certs": {}}
			mux := http.NewServeMux()
			mux.HandleFunc("GET /realms/nebari/.well-known/openid-configuration", func(w http.ResponseWriter, _ *http.Request) {
				discoveryReads.Add(1)
				json.NewEncoder(w).Encode(map[string]string{"jwks_uri": srv.URL + tc.discoveryNames})
			})
			for path, n := range hits {
				mux.HandleFunc("GET "+path, func(w http.ResponseWriter, _ *http.Request) {
					n.Add(1)
					if path == "/unreachable-certs" {
						http.Error(w, "not reachable from the pod", http.StatusServiceUnavailable)
						return
					}
					writeJWKS(t, w, kid, &key.PublicKey)
				})
			}
			srv = httptest.NewServer(mux)
			defer srv.Close()

			keys := ""
			if tc.keysPath != "" {
				keys = srv.URL + tc.keysPath
			}
			id, stop, err := newIdentity(issuer, srv.URL+"/realms/nebari", keys, clientID, "", "", false)
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			defer stop()
			gw, ok := id.(openmeter.GatewayIdentity)
			if !ok {
				t.Fatalf("got %T, want GatewayIdentity", id)
			}
			ready, ok := gw.Tokens.(interface{ Ready() bool })
			if !ok {
				t.Fatalf("token verifier %T has no Ready", gw.Tokens)
			}
			for deadline := time.Now().Add(5 * time.Second); !ready.Ready(); time.Sleep(10 * time.Millisecond) {
				if time.Now().After(deadline) {
					t.Fatal("validator never ready")
				}
			}
			tok := signRS256(t, key, kid, map[string]any{"iss": issuer, "azp": clientID, "exp": time.Now().Add(5 * time.Minute).Unix()})
			if _, err := gw.Tokens.ValidateToken(context.Background(), tok); err != nil {
				t.Fatalf("token refused: %v", err)
			}
			if got := discoveryReads.Load() > 0; got != tc.wantDiscovery {
				t.Errorf("discovery read: got %v, want %v", got, tc.wantDiscovery)
			}
			for path, n := range hits {
				if got, want := n.Load() > 0, path == tc.wantFetched; got != want {
					t.Errorf("%s fetched: got %v, want %v", path, got, want)
				}
			}
		})
	}
}

// writeJWKS writes pub as a one-key JWKS under kid.
func writeJWKS(t *testing.T, w http.ResponseWriter, kid string, pub *rsa.PublicKey) {
	t.Helper()
	set := map[string]any{"keys": []map[string]string{{
		"kty": "RSA", "kid": kid, "use": "sig", "alg": "RS256",
		"n": base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
		"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
	}}}
	if err := json.NewEncoder(w).Encode(set); err != nil {
		t.Error(err)
	}
}

// signRS256 signs claims as an RS256 JWT with kid in its header.
func signRS256(t *testing.T, key *rsa.PrivateKey, kid string, claims map[string]any) string {
	t.Helper()
	enc := func(v any) string {
		b, err := json.Marshal(v)
		if err != nil {
			t.Fatal(err)
		}
		return base64.RawURLEncoding.EncodeToString(b)
	}
	signing := enc(map[string]string{"alg": "RS256", "typ": "JWT", "kid": kid}) + "." + enc(claims)
	sum := sha256.Sum256([]byte(signing))
	sig, err := rsa.SignPKCS1v15(rand.Reader, key, crypto.SHA256, sum[:])
	if err != nil {
		t.Fatal(err)
	}
	return signing + "." + base64.RawURLEncoding.EncodeToString(sig)
}

// With a web app URL, a page request at the console's own address goes to the
// same page under the app's /usage, keeping its query. The API and the health
// check are not redirected, and the target's host is always the app's.
func TestPagesRedirect(t *testing.T) {
	api := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusTeapot) })
	mux, err := newMux(api, "https://llm-keys.example.com")
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range []struct {
		method, path string
		status       int
		location     string
	}{
		{"GET", "/", http.StatusFound, "https://llm-keys.example.com/usage/"},
		{"GET", "/traffic?range=7d&receipt=r1", http.StatusFound, "https://llm-keys.example.com/usage/traffic?range=7d&receipt=r1"},
		{"HEAD", "/spend", http.StatusFound, "https://llm-keys.example.com/usage/spend"},
		// The mux cleans a doubled slash first, on this host; the page
		// redirect then sees /evil.example.com/x.
		{"GET", "//evil.example.com/x", http.StatusTemporaryRedirect, "/evil.example.com/x"},
		{"GET", "/evil.example.com/x", http.StatusFound, "https://llm-keys.example.com/usage/evil.example.com/x"},
		{"POST", "/traffic", http.StatusMethodNotAllowed, ""},
		{"GET", "/api/v1/demo/session", http.StatusTeapot, ""},
		{"POST", "/api/v1/demo/session", http.StatusTeapot, ""},
		{"GET", "/healthz", http.StatusOK, ""},
	} {
		rec := httptest.NewRecorder()
		mux.ServeHTTP(rec, httptest.NewRequest(c.method, "http://usage.example.com"+c.path, nil))
		if rec.Code != c.status || rec.Header().Get("Location") != c.location {
			t.Errorf("%s %s: got %d to %q, want %d to %q", c.method, c.path, rec.Code, rec.Header().Get("Location"), c.status, c.location)
		}
	}
}

// Without a web app URL the console's address serves the API only.
func TestNoPagesWithoutWebAppURL(t *testing.T) {
	mux, err := newMux(http.NotFoundHandler(), "")
	if err != nil {
		t.Fatal(err)
	}
	rec := httptest.NewRecorder()
	mux.ServeHTTP(rec, httptest.NewRequest("GET", "/traffic", nil))
	if rec.Code != http.StatusNotFound {
		t.Errorf("GET /traffic: got %d, want 404", rec.Code)
	}
}

// A web app URL that is not an absolute http(s) URL fails at startup.
func TestPagesRedirectRejectsBadURL(t *testing.T) {
	for _, u := range []string{"llm-keys.example.com", "/usage", "javascript:alert(1)", "https://", "https://a.example.com/?x=1"} {
		if _, err := pagesRedirect(u); err == nil {
			t.Errorf("pagesRedirect(%q): no error", u)
		}
	}
}
