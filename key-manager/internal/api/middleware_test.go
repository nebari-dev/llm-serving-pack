package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/rsa"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"math/big"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"

	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/identity"
	"github.com/nebari-dev/llm-serving-pack/shared/oidc"
)

const (
	testRealm  = "nebari"
	testIssuer = "https://keycloak.example.com"
	testKID    = "test-key-1"
)

// newTestValidator returns a validator whose JWKS (a test server) holds pub
// under testKID, once it is ready.
func newTestValidator(t *testing.T, pub *rsa.PublicKey) *oidc.Validator {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if err := json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "kid": testKID, "use": "sig",
			"n": base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
		}}}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)
	v := oidc.New(oidc.Config{KeysURL: srv.URL, Issuer: testIssuer + "/realms/" + testRealm})
	t.Cleanup(v.Stop)
	for deadline := time.Now().Add(5 * time.Second); !v.Ready(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("validator never ready")
		}
	}
	return v
}

// signToken signs claims as an RS256 JWT with testKID. iss/exp are filled with
// valid defaults unless already present.
func signToken(t *testing.T, priv *rsa.PrivateKey, claims jwt.MapClaims) string {
	t.Helper()
	if _, ok := claims["iss"]; !ok {
		claims["iss"] = testIssuer + "/realms/" + testRealm
	}
	if _, ok := claims["exp"]; !ok {
		claims["exp"] = time.Now().Add(5 * time.Minute).Unix()
	}
	tok := jwt.NewWithClaims(jwt.SigningMethodRS256, claims)
	tok.Header["kid"] = testKID
	s, err := tok.SignedString(priv)
	if err != nil {
		t.Fatalf("signing token: %v", err)
	}
	return s
}

func genKey(t *testing.T) *rsa.PrivateKey {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatalf("generating key: %v", err)
	}
	return key
}

// handlerThatChecksUser writes the extracted username/groups to the response.
func handlerThatChecksUser(t *testing.T) http.Handler {
	t.Helper()
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		user, ok := UserFromContext(r.Context())
		if !ok {
			t.Error("expected user in context, got none")
			http.Error(w, "no user", http.StatusInternalServerError)
			return
		}
		w.Header().Set("X-Username", user.Username)
		groupsJSON, _ := json.Marshal(user.Groups)
		w.Header().Set("X-Groups", string(groupsJSON))
		w.WriteHeader(http.StatusOK)
	})
}

func TestAuthMiddleware(t *testing.T) {
	priv := genKey(t)
	otherPriv := genKey(t)
	validator := newTestValidator(t, &priv.PublicKey)

	tests := []struct {
		name         string
		cfg          AuthConfig
		setupRequest func(r *http.Request)
		wantStatus   int
		wantUsername string
		wantGroups   []string
	}{
		{
			name: "valid bearer token extracts username and groups",
			cfg:  AuthConfig{GroupsClaim: "groups", Validator: validator},
			setupRequest: func(r *http.Request) {
				token := signToken(t, priv, jwt.MapClaims{
					"preferred_username": "alice",
					"groups":             []string{"admins", "users"},
				})
				r.Header.Set("Authorization", "Bearer "+token)
			},
			wantStatus:   http.StatusOK,
			wantUsername: "alice",
			wantGroups:   []string{"admins", "users"},
		},
		{
			name:         "no token returns 401",
			cfg:          AuthConfig{GroupsClaim: "groups", Validator: validator},
			setupRequest: func(r *http.Request) {},
			wantStatus:   http.StatusUnauthorized,
		},
		{
			name: "Authorization header without Bearer prefix returns 401",
			cfg:  AuthConfig{GroupsClaim: "groups", Validator: validator},
			setupRequest: func(r *http.Request) {
				r.Header.Set("Authorization", "some-token")
			},
			wantStatus: http.StatusUnauthorized,
		},
		{
			name: "garbage token returns 401",
			cfg:  AuthConfig{GroupsClaim: "groups", Validator: validator},
			setupRequest: func(r *http.Request) {
				r.Header.Set("Authorization", "Bearer notajwt")
			},
			wantStatus: http.StatusUnauthorized,
		},
		{
			name: "token signed by an unknown key returns 401",
			cfg:  AuthConfig{GroupsClaim: "groups", Validator: validator},
			setupRequest: func(r *http.Request) {
				token := signToken(t, otherPriv, jwt.MapClaims{"preferred_username": "mallory"})
				r.Header.Set("Authorization", "Bearer "+token)
			},
			wantStatus: http.StatusUnauthorized,
		},
		{
			name: "token with wrong issuer returns 401",
			cfg:  AuthConfig{GroupsClaim: "groups", Validator: validator},
			setupRequest: func(r *http.Request) {
				token := signToken(t, priv, jwt.MapClaims{
					"preferred_username": "alice",
					"iss":                "https://evil.example.com/realms/nebari",
				})
				r.Header.Set("Authorization", "Bearer "+token)
			},
			wantStatus: http.StatusUnauthorized,
		},
		{
			name: "expired token returns 401",
			cfg:  AuthConfig{GroupsClaim: "groups", Validator: validator},
			setupRequest: func(r *http.Request) {
				token := signToken(t, priv, jwt.MapClaims{
					"preferred_username": "alice",
					"exp":                time.Now().Add(-time.Hour).Unix(),
				})
				r.Header.Set("Authorization", "Bearer "+token)
			},
			wantStatus: http.StatusUnauthorized,
		},
		{
			name: "custom groups claim name is respected",
			cfg:  AuthConfig{GroupsClaim: "cognito:groups", Validator: validator},
			setupRequest: func(r *http.Request) {
				token := signToken(t, priv, jwt.MapClaims{
					"preferred_username": "henry",
					"cognito:groups":     []string{"cognito-admins"},
				})
				r.Header.Set("Authorization", "Bearer "+token)
			},
			wantStatus:   http.StatusOK,
			wantUsername: "henry",
			wantGroups:   []string{"cognito-admins"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			middleware := AuthMiddleware(tc.cfg)
			var handler http.Handler
			if tc.wantStatus == http.StatusOK {
				handler = middleware(handlerThatChecksUser(t))
			} else {
				handler = middleware(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					t.Error("inner handler should not be called when auth fails")
					w.WriteHeader(http.StatusOK)
				}))
			}

			req := httptest.NewRequest(http.MethodGet, "/api/keys", nil)
			tc.setupRequest(req)
			rec := httptest.NewRecorder()

			handler.ServeHTTP(rec, req)

			if rec.Code != tc.wantStatus {
				t.Errorf("status: got %d, want %d", rec.Code, tc.wantStatus)
			}

			if tc.wantStatus == http.StatusOK {
				if got := rec.Header().Get("X-Username"); got != tc.wantUsername {
					t.Errorf("username: got %q, want %q", got, tc.wantUsername)
				}
				var gotGroups []string
				if err := json.Unmarshal([]byte(rec.Header().Get("X-Groups")), &gotGroups); err != nil {
					t.Fatalf("failed to parse groups header %q: %v", rec.Header().Get("X-Groups"), err)
				}
				if len(gotGroups) != len(tc.wantGroups) {
					t.Fatalf("groups: got %v, want %v", gotGroups, tc.wantGroups)
				}
				for i := range gotGroups {
					if gotGroups[i] != tc.wantGroups[i] {
						t.Errorf("groups[%d]: got %q, want %q", i, gotGroups[i], tc.wantGroups[i])
					}
				}
			}
		})
	}
}

// TestAuthMiddlewareNotReady checks that requests during JWKS warmup get a 503
// with Retry-After, not a 401, so clients can distinguish "auth not online yet".
func TestAuthMiddlewareNotReady(t *testing.T) {
	priv := genKey(t)
	down := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "keycloak starting", http.StatusServiceUnavailable)
	}))
	defer down.Close()
	v := oidc.New(oidc.Config{KeysURL: down.URL, Issuer: testIssuer + "/realms/" + testRealm})
	defer v.Stop()

	handler := AuthMiddleware(AuthConfig{Validator: v})(handlerThatChecksUser(t))
	req := httptest.NewRequest(http.MethodGet, "/api/keys", nil)
	req.Header.Set("Authorization", "Bearer "+signToken(t, priv, jwt.MapClaims{"preferred_username": "alice"}))
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status: got %d, want %d", rec.Code, http.StatusServiceUnavailable)
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Error("expected Retry-After header on 503")
	}
}

// keysUnavailableValidator fails every token the way the validator does when
// a token's key isn't cached and the JWKS can't be fetched.
type keysUnavailableValidator struct{}

func (keysUnavailableValidator) ValidateToken(context.Context, string) (map[string]interface{}, error) {
	return nil, fmt.Errorf("unknown key ID rotated-kid: %w", oidc.ErrKeysUnavailable)
}

// TestAuthMiddlewareKeysUnavailable checks that a token whose key can't be
// fetched (Keycloak down mid key rotation) gets a 503 with Retry-After, not a
// 401 that would send the client to sign in again.
func TestAuthMiddlewareKeysUnavailable(t *testing.T) {
	handler := AuthMiddleware(AuthConfig{Validator: keysUnavailableValidator{}})(handlerThatChecksUser(t))
	req := httptest.NewRequest(http.MethodGet, "/api/keys", nil)
	req.Header.Set("Authorization", "Bearer some.signed.token")
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusServiceUnavailable {
		t.Fatalf("status: got %d, want %d", rec.Code, http.StatusServiceUnavailable)
	}
	if rec.Header().Get("Retry-After") == "" {
		t.Error("expected Retry-After header on 503")
	}
}

// TestAuthMiddlewareMisconfigured checks that a non-dev config without a
// validator fails closed with 500 rather than admitting the request.
func TestAuthMiddlewareMisconfigured(t *testing.T) {
	handler := AuthMiddleware(AuthConfig{})(handlerThatChecksUser(t))
	req := httptest.NewRequest(http.MethodGet, "/api/keys", nil)
	req.Header.Set("Authorization", "Bearer whatever")
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status: got %d, want %d", rec.Code, http.StatusInternalServerError)
	}
}

// fakeValidator is a TokenValidator stand-in: it records the context and token it
// was handed and returns canned claims, so middleware behaviour can be tested
// without a real JWKS or Keycloak.
type fakeValidator struct {
	claims map[string]interface{}
	err    error
	gotCtx context.Context
	gotTok string
}

func (f *fakeValidator) ValidateToken(ctx context.Context, token string) (map[string]interface{}, error) {
	f.gotCtx = ctx
	f.gotTok = token
	return f.claims, f.err
}

// TestAuthMiddlewareWithFakeValidator proves AuthConfig.Validator is satisfied by
// any TokenValidator: the middleware passes the request context and bearer token
// through and maps the returned claims onto the request identity, with no
// *JWTValidator or Keycloak involved.
func TestAuthMiddlewareWithFakeValidator(t *testing.T) {
	fake := &fakeValidator{claims: map[string]interface{}{
		"preferred_username": "fakeuser",
		"groups":             []interface{}{"llm"},
	}}
	handler := AuthMiddleware(AuthConfig{Validator: fake})(handlerThatChecksUser(t))
	req := httptest.NewRequest(http.MethodGet, "/api/keys", nil)
	req.Header.Set("Authorization", "Bearer abc.def.ghi")
	rec := httptest.NewRecorder()

	handler.ServeHTTP(rec, req)

	if rec.Code != http.StatusOK {
		t.Fatalf("status: got %d, want %d", rec.Code, http.StatusOK)
	}
	if got := rec.Header().Get("X-Username"); got != "fakeuser" {
		t.Errorf("username: got %q, want %q", got, "fakeuser")
	}
	if fake.gotTok != "abc.def.ghi" {
		t.Errorf("validator received token %q, want the bearer value", fake.gotTok)
	}
	if fake.gotCtx == nil {
		t.Error("validator received a nil context; middleware should pass the request context through")
	}
}

func TestAuthMiddlewareDevMode(t *testing.T) {
	devIdentity := UserInfo{
		Username: "dev",
		Name:     "Dev User",
		Email:    "dev@local",
		Groups:   []string{"llm"},
	}

	tests := []struct {
		name         string
		setupRequest func(r *http.Request)
		wantUsername string
		wantGroups   []string
	}{
		{
			name:         "no token injects the dev identity instead of returning 401",
			setupRequest: func(r *http.Request) {},
			wantUsername: "dev",
			wantGroups:   []string{"llm"},
		},
		{
			name: "a supplied bearer token is ignored in favor of the dev identity",
			setupRequest: func(r *http.Request) {
				r.Header.Set("Authorization", "Bearer some-token")
			},
			wantUsername: "dev",
			wantGroups:   []string{"llm"},
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			cfg := AuthConfig{
				GroupsClaim: "groups",
				DevMode:     true,
				DevIdentity: devIdentity,
			}
			handler := AuthMiddleware(cfg)(handlerThatChecksUser(t))

			req := httptest.NewRequest(http.MethodGet, "/api/me", nil)
			tc.setupRequest(req)
			rec := httptest.NewRecorder()

			handler.ServeHTTP(rec, req)

			if rec.Code != http.StatusOK {
				t.Fatalf("status: got %d, want %d", rec.Code, http.StatusOK)
			}
			if got := rec.Header().Get("X-Username"); got != tc.wantUsername {
				t.Errorf("username: got %q, want %q", got, tc.wantUsername)
			}
			var gotGroups []string
			if err := json.Unmarshal([]byte(rec.Header().Get("X-Groups")), &gotGroups); err != nil {
				t.Fatalf("failed to parse groups header: %v", err)
			}
			if len(gotGroups) != len(tc.wantGroups) {
				t.Fatalf("groups: got %v, want %v", gotGroups, tc.wantGroups)
			}
			for i := range gotGroups {
				if gotGroups[i] != tc.wantGroups[i] {
					t.Errorf("groups[%d]: got %q, want %q", i, gotGroups[i], tc.wantGroups[i])
				}
			}
		})
	}
}

func TestUserInfoFromClaims(t *testing.T) {
	t.Run("extracts name, email, username, groups", func(t *testing.T) {
		u := userInfoFromClaims(map[string]interface{}{
			"preferred_username": "chuck",
			"name":               "Chuck Norris",
			"email":              "chuck@example.com",
			"groups":             []interface{}{"llm"},
		}, "groups")
		if u.Username != "chuck" {
			t.Errorf("username: got %q, want %q", u.Username, "chuck")
		}
		if u.Name != "Chuck Norris" {
			t.Errorf("name: got %q, want %q", u.Name, "Chuck Norris")
		}
		if u.Email != "chuck@example.com" {
			t.Errorf("email: got %q, want %q", u.Email, "chuck@example.com")
		}
		if len(u.Groups) != 1 || u.Groups[0] != "llm" {
			t.Errorf("groups: got %v, want [llm]", u.Groups)
		}
	})

	t.Run("falls back to sub when preferred_username absent", func(t *testing.T) {
		u := userInfoFromClaims(map[string]interface{}{"sub": "abc-123"}, "groups")
		if u.Username != "abc-123" {
			t.Errorf("username: got %q, want %q", u.Username, "abc-123")
		}
		if u.Name != "" || u.Email != "" {
			t.Errorf("expected empty name/email, got %q/%q", u.Name, u.Email)
		}
		if len(u.Groups) != 0 {
			t.Errorf("expected empty groups, got %v", u.Groups)
		}
	})
}

func TestExtractGroups(t *testing.T) {
	tests := []struct {
		name   string
		claims map[string]interface{}
		claim  string
		want   []string
	}{
		{"interface array", map[string]interface{}{"groups": []interface{}{"a", "b"}}, "groups", []string{"a", "b"}},
		{"single string", map[string]interface{}{"groups": "solo"}, "groups", []string{"solo"}},
		{"missing", map[string]interface{}{}, "groups", []string{}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			got := extractGroups(tc.claims, tc.claim)
			if len(got) != len(tc.want) {
				t.Fatalf("got %v, want %v", got, tc.want)
			}
			for i := range got {
				if got[i] != tc.want[i] {
					t.Errorf("[%d]: got %q, want %q", i, got[i], tc.want[i])
				}
			}
		})
	}
}

func TestUserFromContextReturnsFalseWhenNoUserSet(t *testing.T) {
	req := httptest.NewRequest(http.MethodGet, "/", nil)
	user, ok := UserFromContext(req.Context())
	if ok {
		t.Errorf("expected ok=false when no user set, got ok=true with user=%v", user)
	}
	if user != nil {
		t.Errorf("expected nil user when not set, got %v", user)
	}
}

// newConfiguredValidator is newTestValidator with the client pin and trusted
// clients of cfg (its KeysURL and Issuer are filled in here).
func newConfiguredValidator(t *testing.T, pub *rsa.PublicKey, cfg oidc.Config) *oidc.Validator {
	t.Helper()
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		if err := json.NewEncoder(w).Encode(map[string]any{"keys": []map[string]string{{
			"kty": "RSA", "kid": testKID, "use": "sig",
			"n": base64.RawURLEncoding.EncodeToString(pub.N.Bytes()),
			"e": base64.RawURLEncoding.EncodeToString(big.NewInt(int64(pub.E)).Bytes()),
		}}}); err != nil {
			t.Error(err)
		}
	}))
	t.Cleanup(srv.Close)
	cfg.KeysURL, cfg.Issuer = srv.URL, testIssuer+"/realms/"+testRealm
	v := oidc.New(cfg)
	t.Cleanup(v.Stop)
	for deadline := time.Now().Add(5 * time.Second); !v.Ready(); time.Sleep(5 * time.Millisecond) {
		if time.Now().After(deadline) {
			t.Fatal("validator never ready")
		}
	}
	return v
}

// TestAuthMiddlewareTrustedClients is P14: a trusted client's token (azp and
// aud both matching one entry) reaches the model list and limits routes only
// and gets 403 everywhere else; the SPA's token is accepted everywhere as
// today; a half match is 401. With ClientID empty a trusted token is still
// held to its routes.
func TestAuthMiddlewareTrustedClients(t *testing.T) {
	priv := genKey(t)
	entry := oidc.TrustedClient{ClientID: "javo-javo", Audience: "llm-models"}
	trusted := []oidc.TrustedClient{entry}
	pinned := newConfiguredValidator(t, &priv.PublicKey, oidc.Config{ClientID: "spa", Trusted: trusted})
	open := newConfiguredValidator(t, &priv.PublicKey, oidc.Config{Trusted: trusted})

	spa := jwt.MapClaims{"azp": "spa", "aud": "account"}
	broker := jwt.MapClaims{"azp": "javo-javo", "aud": "llm-models", "groups": []string{"/llm"}}
	otherAud := jwt.MapClaims{"azp": "javo-javo", "aud": "frames"}
	otherAzp := jwt.MapClaims{"azp": "other", "aud": "llm-models"}

	tests := []struct {
		name        string
		validator   *oidc.Validator
		claims      jwt.MapClaims
		method      string
		path        string
		wantStatus  int
		wantTrusted bool
	}{
		{"SPA: model list", pinned, spa, http.MethodGet, "/api/models", http.StatusOK, false},
		{"SPA: keys", pinned, spa, http.MethodGet, "/api/keys", http.StatusOK, false},
		{"SPA: create key", pinned, spa, http.MethodPost, "/api/keys", http.StatusOK, false},
		{"SPA: me", pinned, spa, http.MethodGet, "/api/me", http.StatusOK, false},
		{"SPA: limits admin", pinned, spa, http.MethodPut, "/api/limits/groups", http.StatusOK, false},

		{"trusted: model list", pinned, broker, http.MethodGet, "/api/models", http.StatusOK, true},
		{"trusted: own limit", pinned, broker, http.MethodGet, "/api/limits/me", http.StatusOK, true},
		{"trusted: limits list", pinned, broker, http.MethodGet, "/api/limits", http.StatusOK, true},
		{"trusted: put default", pinned, broker, http.MethodPut, "/api/limits/default", http.StatusOK, true},
		{"trusted: delete default", pinned, broker, http.MethodDelete, "/api/limits/default", http.StatusOK, true},
		{"trusted: put group", pinned, broker, http.MethodPut, "/api/limits/groups", http.StatusOK, true},
		{"trusted: delete group", pinned, broker, http.MethodDelete, "/api/limits/groups", http.StatusOK, true},
		{"trusted: put person", pinned, broker, http.MethodPut, "/api/limits/people", http.StatusOK, true},
		{"trusted: delete person", pinned, broker, http.MethodDelete, "/api/limits/people", http.StatusOK, true},
		{"trusted: keys", pinned, broker, http.MethodGet, "/api/keys", http.StatusForbidden, false},
		{"trusted: admin models", pinned, broker, http.MethodGet, "/api/admin/models", http.StatusForbidden, false},
		{"trusted: admin keys", pinned, broker, http.MethodGet, "/api/admin/keys", http.StatusForbidden, false},
		{"trusted: rename a key", pinned, broker, http.MethodPatch, "/api/keys/ns/m/c", http.StatusForbidden, false},
		{"trusted: admin revoke", pinned, broker, http.MethodDelete, "/api/admin/keys/ns/m/c", http.StatusForbidden, false},
		{"trusted: create key", pinned, broker, http.MethodPost, "/api/keys", http.StatusForbidden, false},
		{"trusted: delete key", pinned, broker, http.MethodDelete, "/api/keys/ns/m/c", http.StatusForbidden, false},
		{"trusted: me", pinned, broker, http.MethodGet, "/api/me", http.StatusForbidden, false},
		{"trusted: post model list", pinned, broker, http.MethodPost, "/api/models", http.StatusForbidden, false},
		{"trusted: put own limit", pinned, broker, http.MethodPut, "/api/limits/me", http.StatusForbidden, false},
		{"trusted: model list with a trailing slash", pinned, broker, http.MethodGet, "/api/models/", http.StatusForbidden, false},
		{"trusted: dot segments", pinned, broker, http.MethodGet, "/api/limits/../keys", http.StatusForbidden, false},
		{"trusted: under a limits path", pinned, broker, http.MethodDelete, "/api/limits/groups/x", http.StatusForbidden, false},

		{"azp matches, aud another", pinned, otherAud, http.MethodGet, "/api/models", http.StatusUnauthorized, false},
		{"aud matches, azp another", pinned, otherAzp, http.MethodGet, "/api/models", http.StatusUnauthorized, false},

		{"ClientID empty: trusted on model list", open, broker, http.MethodGet, "/api/models", http.StatusOK, true},
		{"ClientID empty: trusted on keys", open, broker, http.MethodGet, "/api/keys", http.StatusForbidden, false},
		{"ClientID empty: trusted on me", open, broker, http.MethodGet, "/api/me", http.StatusForbidden, false},
		{"ClientID empty: other client on keys", open, otherAud, http.MethodGet, "/api/keys", http.StatusOK, false},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			called := false
			inner := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				called = true
				got, ok := TrustedClientFromContext(r.Context())
				if ok != tc.wantTrusted {
					t.Errorf("TrustedClientFromContext: got %v, want %v", ok, tc.wantTrusted)
				}
				if ok && got != entry {
					t.Errorf("trusted entry: got %+v, want %+v", got, entry)
				}
				if _, ok := UserFromContext(r.Context()); !ok {
					t.Error("expected user in context")
				}
				w.WriteHeader(http.StatusOK)
			})
			handler := AuthMiddleware(AuthConfig{GroupsClaim: "groups", Validator: tc.validator})(inner)
			claims := jwt.MapClaims{"preferred_username": "alice"}
			for k, v := range tc.claims {
				claims[k] = v
			}
			req := httptest.NewRequest(tc.method, "/", nil)
			req.URL.Path = tc.path
			req.Header.Set("Authorization", "Bearer "+signToken(t, priv, claims))
			rec := httptest.NewRecorder()

			handler.ServeHTTP(rec, req)

			if rec.Code != tc.wantStatus {
				t.Errorf("status: got %d, want %d (body %q)", rec.Code, tc.wantStatus, rec.Body.String())
			}
			if called != (tc.wantStatus == http.StatusOK) {
				t.Errorf("inner handler called: %v", called)
			}
		})
	}
}

// fakeRecorder is an IdentityRecorder stand-in: it keeps what it was handed
// and answers err.
type fakeRecorder struct {
	got []identity.Seen
	err error
}

func (f *fakeRecorder) Record(_ context.Context, s identity.Seen) error {
	f.got = append(f.got, s)
	return f.err
}

// TestAuthMiddlewareRecordsIdentity is P14/P17: every accepted token hands
// its sub, groups and username to the identity record, a trusted client's
// too, also when its route is then refused; a refused token, dev mode and a
// token with no sub record nothing; a failed write is logged without the
// token and the request still succeeds.
func TestAuthMiddlewareRecordsIdentity(t *testing.T) {
	priv := genKey(t)
	trusted := []oidc.TrustedClient{{ClientID: "javo-javo", Audience: "llm-models"}}
	v := newConfiguredValidator(t, &priv.PublicKey, oidc.Config{ClientID: "spa", Trusted: trusted})

	alice := jwt.MapClaims{"azp": "spa", "sub": "sub-alice", "preferred_username": "alice", "groups": []string{"/llm", "/team-a"}}
	broker := jwt.MapClaims{"azp": "javo-javo", "aud": "llm-models", "sub": "sub-bob", "preferred_username": "bob", "groups": []string{"/team-b"}}
	noName := jwt.MapClaims{"azp": "spa", "sub": "sub-carol"}
	noSub := jwt.MapClaims{"azp": "spa", "preferred_username": "dave"}
	otherAzp := jwt.MapClaims{"azp": "other", "sub": "sub-eve", "preferred_username": "eve"}

	tests := []struct {
		name       string
		claims     jwt.MapClaims // nil: dev mode, no token
		path       string
		recordErr  error
		wantStatus int
		want       []identity.Seen
	}{
		{"SPA token", alice, "/api/keys", nil, http.StatusOK,
			[]identity.Seen{{Subject: "sub-alice", Username: "alice", Groups: []string{"/llm", "/team-a"}}}},
		{"trusted client token", broker, "/api/models", nil, http.StatusOK,
			[]identity.Seen{{Subject: "sub-bob", Username: "bob", Groups: []string{"/team-b"}}}},
		{"trusted client token on a refused route", broker, "/api/keys", nil, http.StatusForbidden,
			[]identity.Seen{{Subject: "sub-bob", Username: "bob", Groups: []string{"/team-b"}}}},
		{"no preferred_username: the sub stands in, as for key ownership", noName, "/api/keys", nil, http.StatusOK,
			[]identity.Seen{{Subject: "sub-carol", Username: "sub-carol", Groups: []string{}}}},
		{"no sub: nothing to record", noSub, "/api/keys", nil, http.StatusOK, nil},
		{"refused token", otherAzp, "/api/keys", nil, http.StatusUnauthorized, nil},
		{"dev mode", nil, "/api/keys", nil, http.StatusOK, nil},
		{"failed write: logged, request still succeeds", alice, "/api/keys", errors.New("configmaps is forbidden"), http.StatusOK,
			[]identity.Seen{{Subject: "sub-alice", Username: "alice", Groups: []string{"/llm", "/team-a"}}}},
	}
	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			rec := &fakeRecorder{err: tc.recordErr}
			var logs bytes.Buffer
			cfg := AuthConfig{
				GroupsClaim: "groups",
				Validator:   v,
				Recorder:    rec,
				Logger:      slog.New(slog.NewTextHandler(&logs, nil)),
			}
			if tc.claims == nil {
				cfg = AuthConfig{DevMode: true, DevIdentity: UserInfo{Username: "dev", Groups: []string{"llm"}}, Recorder: rec}
			}
			inner := http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
			handler := AuthMiddleware(cfg)(inner)
			req := httptest.NewRequest(http.MethodGet, tc.path, nil)
			token := ""
			if tc.claims != nil {
				token = signToken(t, priv, tc.claims)
				req.Header.Set("Authorization", "Bearer "+token)
			}
			w := httptest.NewRecorder()

			handler.ServeHTTP(w, req)

			if w.Code != tc.wantStatus {
				t.Errorf("status: got %d, want %d (body %q)", w.Code, tc.wantStatus, w.Body.String())
			}
			if len(rec.got) != len(tc.want) {
				t.Fatalf("recorded %+v, want %+v", rec.got, tc.want)
			}
			for i, g := range rec.got {
				wnt := tc.want[i]
				if g.Subject != wnt.Subject || g.Username != wnt.Username || !slices.Equal(g.Groups, wnt.Groups) {
					t.Errorf("recorded %+v, want %+v", g, wnt)
				}
			}
			logged := logs.String()
			if tc.recordErr != nil && !strings.Contains(logged, "configmaps is forbidden") {
				t.Errorf("failed write not logged: %q", logged)
			}
			if tc.recordErr == nil && logged != "" {
				t.Errorf("unexpected log: %q", logged)
			}
			if token != "" && strings.Contains(logged, token) {
				t.Error("the token was logged")
			}
		})
	}
}
