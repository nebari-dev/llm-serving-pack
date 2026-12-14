package api

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"net/http"
	"strings"

	"github.com/nebari-dev/llm-serving-pack/key-manager/internal/identity"
	"github.com/nebari-dev/llm-serving-pack/shared/oidc"
)

// UserInfo holds the authenticated user's identity extracted from JWT claims.
type UserInfo struct {
	Username string
	// Subject is the token's "sub" claim: the user's stable identity. Empty
	// for the injected dev-mode identity.
	Subject string
	Name    string
	Email   string
	Groups  []string
}

type contextKey string

const (
	userContextKey    contextKey = "user"
	trustedContextKey contextKey = "trusted-client"
)

// UserFromContext extracts the UserInfo from the request context.
// Returns nil, false if no user has been set.
func UserFromContext(ctx context.Context) (*UserInfo, bool) {
	user, ok := ctx.Value(userContextKey).(*UserInfo)
	return user, ok && user != nil
}

// TrustedClientFromContext returns the trusted client (oidc.Config.Trusted)
// whose token authenticated the request, if it was one's. Such a request may
// reach only the routes trustedRoute allows.
func TrustedClientFromContext(ctx context.Context) (oidc.TrustedClient, bool) {
	tc, ok := ctx.Value(trustedContextKey).(oidc.TrustedClient)
	return tc, ok
}

// TrustedClassifier tells whether verified claims were accepted as a trusted
// client's (oidc.Config.Trusted). *oidc.Validator implements it; a
// TokenValidator that does not has no trusted clients.
type TrustedClassifier interface {
	AcceptedAsTrusted(claims map[string]interface{}) (oidc.TrustedClient, bool)
}

// trustedRoutes are the only method and path pairs a trusted client's token
// may call (P14): the model list, the caller's own limit, and the limits
// admin routes, where the limits handler still requires an admin group.
// Paths match exactly, so a trailing slash, a dot segment or a deeper path
// is refused.
var trustedRoutes = map[string]bool{
	"GET /api/models":            true,
	"GET /api/limits/me":         true,
	"GET /api/limits":            true,
	"PUT /api/limits/default":    true,
	"DELETE /api/limits/default": true,
	"PUT /api/limits/groups":     true,
	"DELETE /api/limits/groups":  true,
	"PUT /api/limits/people":     true,
	"DELETE /api/limits/people":  true,
}

// trustedRoute reports whether r may proceed: always for a token that is not
// a trusted client's, and for a trusted client's only on trustedRoutes.
func trustedRoute(r *http.Request) bool {
	if _, ok := TrustedClientFromContext(r.Context()); !ok {
		return true
	}
	return trustedRoutes[r.Method+" "+r.URL.Path]
}

// TokenValidator verifies a bearer token and returns its claims.
// *oidc.Validator is the production implementation (Keycloak JWKS); the
// middleware depends on this interface so tests can substitute a fake. The
// context bounds any JWKS fetch the validation may trigger.
type TokenValidator interface {
	ValidateToken(ctx context.Context, tokenString string) (map[string]interface{}, error)
}

// IdentityRecorder keeps each person's current groups and username (P17).
// *identity.ConfigMapRecorder implements it.
type IdentityRecorder interface {
	Record(ctx context.Context, s identity.Seen) error
}

// AuthConfig configures the auth middleware.
type AuthConfig struct {
	// GroupsClaim is the JWT claim containing groups (default: "groups").
	GroupsClaim string
	// Validator verifies bearer tokens against Keycloak's JWKS (signature,
	// expiry, issuer). Required unless DevMode is true. Typed as an interface so
	// tests can substitute a fake; production uses *oidc.Validator.
	Validator TokenValidator
	// DevMode disables token handling and injects DevIdentity into every
	// request. It exists so the UI can run on a local cluster that has no
	// Keycloak in front of it. It is off by default and must never be enabled
	// in a real deployment.
	DevMode bool
	// DevIdentity is the user injected into the request context when DevMode
	// is on. Ignored when DevMode is false.
	DevIdentity UserInfo
	// Recorder, when set, is handed the sub, groups and username of every
	// accepted token (P14, P17), a trusted client's included. A failed
	// write is logged and never fails the request. Not used in DevMode.
	Recorder IdentityRecorder
	// Logger logs failed identity writes (default slog.Default()).
	Logger *slog.Logger
}

// AuthMiddleware returns HTTP middleware that authenticates requests by their
// bearer token: the access token the gateway forwards after signing a person
// in, or a trusted client's token on the in-cluster Service. It extracts the
// token from the Authorization header, verifies it against the realm's JWKS
// via cfg.Validator, and injects the resulting identity into the request
// context.
func AuthMiddleware(cfg AuthConfig) func(http.Handler) http.Handler {
	if cfg.GroupsClaim == "" {
		cfg.GroupsClaim = "groups"
	}
	if cfg.Logger == nil {
		cfg.Logger = slog.Default()
	}

	return func(next http.Handler) http.Handler {
		return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			// Dev mode: skip token handling entirely and inject a fixed identity
			// so the UI works without an OIDC provider in front.
			if cfg.DevMode {
				devUser := cfg.DevIdentity
				ctx := context.WithValue(r.Context(), userContextKey, &devUser)
				next.ServeHTTP(w, r.WithContext(ctx))
				return
			}

			if cfg.Validator == nil {
				http.Error(w, "auth not configured", http.StatusInternalServerError)
				return
			}

			token, err := extractBearerToken(r)
			if err != nil {
				http.Error(w, "unauthorized: "+err.Error(), http.StatusUnauthorized)
				return
			}

			claims, err := cfg.Validator.ValidateToken(r.Context(), token)
			if err != nil {
				// Keycloak's signing keys not fetched yet, or a token's key
				// can't be fetched: transient, tell the client to retry.
				if errors.Is(err, oidc.ErrNotReady) || errors.Is(err, oidc.ErrKeysUnavailable) {
					w.Header().Set("Retry-After", "5")
					http.Error(w, "auth unavailable: "+err.Error(), http.StatusServiceUnavailable)
					return
				}
				http.Error(w, "unauthorized: "+err.Error(), http.StatusUnauthorized)
				return
			}

			user := userInfoFromClaims(claims, cfg.GroupsClaim)
			recordIdentity(r.Context(), cfg, user)
			ctx := context.WithValue(r.Context(), userContextKey, user)
			if tv, ok := cfg.Validator.(TrustedClassifier); ok {
				if tc, ok := tv.AcceptedAsTrusted(claims); ok {
					ctx = context.WithValue(ctx, trustedContextKey, tc)
				}
			}
			r = r.WithContext(ctx)
			if !trustedRoute(r) {
				http.Error(w, "forbidden: this client may not call this route", http.StatusForbidden)
				return
			}
			next.ServeHTTP(w, r)
		})
	}
}

// recordIdentity hands an accepted token's identity to cfg.Recorder. The
// username is UserInfo.Username, preferred_username or, without one, the
// sub, the same name a key's creator is stored under, so a key with no
// creator subject finds its owner by it. A token with no sub has no record.
func recordIdentity(ctx context.Context, cfg AuthConfig, user *UserInfo) {
	if cfg.Recorder == nil || user.Subject == "" {
		return
	}
	err := cfg.Recorder.Record(ctx, identity.Seen{Subject: user.Subject, Username: user.Username, Groups: user.Groups})
	if err != nil {
		cfg.Logger.Error("recording identity failed", "subject", user.Subject, "error", err)
	}
}

// extractBearerToken returns the raw JWT from the Authorization: Bearer header.
func extractBearerToken(r *http.Request) (string, error) {
	authHeader := r.Header.Get("Authorization")
	if authHeader == "" {
		return "", fmt.Errorf("no Authorization header")
	}
	if !strings.HasPrefix(authHeader, "Bearer ") {
		return "", fmt.Errorf("authorization header must use Bearer scheme")
	}
	token := strings.TrimPrefix(authHeader, "Bearer ")
	if token == "" {
		return "", fmt.Errorf("bearer token is empty")
	}
	return token, nil
}

// userInfoFromClaims builds a UserInfo from a set of verified JWT claims.
func userInfoFromClaims(claims map[string]interface{}, groupsClaim string) *UserInfo {
	username, _ := claims["preferred_username"].(string)
	if username == "" {
		// Fall back to the subject when preferred_username is absent.
		username, _ = claims["sub"].(string)
	}
	subject, _ := claims["sub"].(string)
	name, _ := claims["name"].(string)
	email, _ := claims["email"].(string)

	return &UserInfo{
		Username: username,
		Subject:  subject,
		Name:     name,
		Email:    email,
		Groups:   extractGroups(claims, groupsClaim),
	}
}

// extractGroups reads the groups claim from JWT claims.
// Supports both []string (array) and string (single value) formats.
// Returns an empty slice when the claim is absent.
func extractGroups(claims map[string]interface{}, claimName string) []string {
	raw, ok := claims[claimName]
	if !ok {
		return []string{}
	}

	switch v := raw.(type) {
	case []interface{}:
		groups := make([]string, 0, len(v))
		for _, item := range v {
			if s, ok := item.(string); ok {
				groups = append(groups, s)
			}
		}
		return groups
	case []string:
		return v
	case string:
		return []string{v}
	default:
		return []string{}
	}
}
