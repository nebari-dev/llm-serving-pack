package api

import (
	"net/http"

	"github.com/nebari-dev/llm-serving-pack/shared/oidc"
)

// AdminGroups is a set of groups whose members may call admin routes. Groups
// are compared in one form's normal form, the rule model access uses. The
// zero value has no groups, so nobody is an admin.
type AdminGroups struct {
	groups map[string]struct{}
	form   oidc.GroupForm
}

// NewAdminGroups returns the set of groups, compared in form.
func NewAdminGroups(groups []string, form oidc.GroupForm) AdminGroups {
	a := AdminGroups{groups: make(map[string]struct{}, len(groups)), form: form}
	for _, g := range groups {
		if n := form.Normalize(g); n != "" {
			a.groups[n] = struct{}{}
		}
	}
	return a
}

// Has reports whether user is in one of the groups.
func (a AdminGroups) Has(user *UserInfo) bool {
	for _, g := range user.Groups {
		if _, ok := a.groups[a.form.Normalize(g)]; ok {
			return true
		}
	}
	return false
}

// Require wraps next so only a person in one of the groups reaches it.
// Anyone else signed in gets 403, and a request with no user 401.
func (a AdminGroups) Require(next http.HandlerFunc) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		user, ok := UserFromContext(r.Context())
		if !ok {
			http.Error(w, "unauthorized", http.StatusUnauthorized)
			return
		}
		if !a.Has(user) {
			http.Error(w, "forbidden: not an admin", http.StatusForbidden)
			return
		}
		next(w, r)
	}
}
