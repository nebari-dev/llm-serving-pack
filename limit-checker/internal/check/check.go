// Package check decides whether a model call is over its caller's spend
// limit. A decision reads limits, key owners and the in-memory spend; it
// never calls OpenMeter.
package check

import (
	"context"
	"log/slog"
	"time"

	"github.com/nebari-dev/llm-serving-pack/shared/limits"
	"github.com/nebari-dev/llm-serving-pack/shared/oidc"
)

// GroupsMaxAge is how old a key owner's recorded groups may be and still be
// used for a limit (Q58). sources.Owners applies it: an older record is
// answered as no groups, so the owner's person entry and then the default
// apply.
const GroupsMaxAge = 7 * 24 * time.Hour

// Fail-open reasons, the `reason` attribute of llm.limit.fail_open.
const (
	ReasonOwnerLookup    = "owner_lookup"
	ReasonLimits         = "limits"
	ReasonSpendNotLoaded = "spend_not_loaded"
	ReasonNoSubject      = "no_subject"
	// ReasonNoRoute is set by the external processor, before Decide, for a
	// call whose route name does not say which endpoint it came through.
	ReasonNoRoute = "no_route"
)

// Caller is who a model call is for, from the request headers.
type Caller struct {
	Subject  string
	Groups   []string
	ClientID string // set for an API-key call
}

// Decision is the answer for one call. Refuse means over the limit. A
// non-empty FailOpen is the reason the call passes unchecked. Spent and
// Limit are what the decision compared; a nil Limit is no limit.
type Decision struct {
	Refuse   bool
	FailOpen string // "" or the reason
	Spent    limits.Amount
	Limit    *limits.Amount
}

// Limits is the current set of stored limits.
type Limits interface {
	Current(ctx context.Context) (limits.Set, error)
}

// Owners maps an API key to its owner.
type Owners interface {
	// groups are the owner's recorded current groups; nil when none are recorded.
	Owner(ctx context.Context, clientID string) (subject string, groups []string, found bool, err error)
}

// Spend is the in-memory spend of every subject in the current period.
// loaded is false before the first successful refresh of the period that now is in.
type Spend interface {
	Spent(subject string) (amount limits.Amount, age time.Duration, loaded bool)
}

// Checker decides calls from Limits, Owners and Spend.
type Checker struct {
	Limits Limits
	Spend  Spend
	Owners Owners
	// Form is how group names are compared, the key manager's setting.
	Form oidc.GroupForm
	// Now is declared by the spec and not read by Decide: the period and
	// the age of the spend are Spend's.
	Now func() time.Time
}

// Decide answers one call. An API-key call is limited as its owner with the
// groups Owners answers (never the groups frozen on the key); an unknown key
// is its own subject with no groups. A call with neither a subject nor a
// client id, a failure to learn the owner or the limits, or spend not yet
// loaded for this month, lets the call through with FailOpen set and logs
// one line.
//
// Decide never calls OpenMeter.
func (c *Checker) Decide(ctx context.Context, who Caller) Decision {
	if who.ClientID == "" && who.Subject == "" {
		// Spend is never attributed to "", so no limit could be enforced.
		return failOpen(ReasonNoSubject, nil)
	}
	subject, groups := who.Subject, who.Groups
	if who.ClientID != "" {
		owner, ownerGroups, found, err := c.Owners.Owner(ctx, who.ClientID)
		if err != nil {
			return failOpen(ReasonOwnerLookup, nil, "client_id", who.ClientID, "error", err)
		}
		subject, groups = who.ClientID, nil
		if found && owner != "" {
			subject, groups = owner, ownerGroups
		}
	}

	set, err := c.Limits.Current(ctx)
	if err != nil {
		return failOpen(ReasonLimits, nil, "error", err)
	}
	eff := set.Effective(subject, groups, c.Form)

	spent, _, loaded := c.Spend.Spent(subject)
	if !loaded {
		return failOpen(ReasonSpendNotLoaded, eff.Limit)
	}
	return Decision{Refuse: limits.Over(spent, eff.Limit), Spent: spent, Limit: eff.Limit}
}

// failOpen logs the one line a fail-open check writes and returns its
// decision. Errors from the sources carry status, never a credential.
func failOpen(reason string, limit *limits.Amount, attrs ...any) Decision {
	slog.Default().Warn("limit check failed open", append([]any{"reason", reason}, attrs...)...)
	return Decision{FailOpen: reason, Limit: limit}
}
