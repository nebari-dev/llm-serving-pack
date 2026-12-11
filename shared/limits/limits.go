// Package limits decides a person's effective spend limit and the current
// limit period. The key manager and the limit checker share it so both
// answer the same way.
package limits

import (
	"encoding/json"
	"fmt"
	"math/big"
	"strings"
	"time"

	"github.com/nebari-dev/llm-serving-pack/shared/oidc"
)

// Amount is a non-negative decimal USD amount. It is exact (no floats) and
// marshals as a JSON string. The zero value is 0.
type Amount struct{ r *big.Rat }

// ParseAmount reads a plain decimal: digits, optionally followed by "." and
// more digits. Signs, exponents, spaces and the empty string are refused.
func ParseAmount(s string) (Amount, error) {
	if !validDecimal(s) {
		return Amount{}, fmt.Errorf("amount %q: want a non-negative decimal such as \"10\" or \"10.50\"", s)
	}
	r, ok := new(big.Rat).SetString(s)
	if !ok {
		return Amount{}, fmt.Errorf("amount %q: not a decimal", s)
	}
	return Amount{r: r}, nil
}

func validDecimal(s string) bool {
	whole, frac, hasDot := strings.Cut(s, ".")
	if whole == "" || !allDigits(whole) {
		return false
	}
	return !hasDot || (frac != "" && allDigits(frac))
}

func allDigits(s string) bool {
	for i := 0; i < len(s); i++ {
		if s[i] < '0' || s[i] > '9' {
			return false
		}
	}
	return true
}

func (a Amount) rat() *big.Rat {
	if a.r == nil {
		return new(big.Rat)
	}
	return a.r
}

// Cmp compares a and b: -1, 0 or +1.
func (a Amount) Cmp(b Amount) int { return a.rat().Cmp(b.rat()) }

// Add returns a+b.
func (a Amount) Add(b Amount) Amount {
	return Amount{r: new(big.Rat).Add(a.rat(), b.rat())}
}

// String is the plain decimal with no trailing zeros: "10", "10.5".
func (a Amount) String() string {
	s := a.rat().FloatString(20)
	if strings.Contains(s, ".") {
		s = strings.TrimRight(s, "0")
		s = strings.TrimSuffix(s, ".")
	}
	return s
}

// MarshalJSON writes the amount as a JSON string.
func (a Amount) MarshalJSON() ([]byte, error) { return json.Marshal(a.String()) }

// UnmarshalJSON reads a JSON string only; a JSON number is an error.
func (a *Amount) UnmarshalJSON(b []byte) error {
	var s string
	if err := json.Unmarshal(b, &s); err != nil {
		return fmt.Errorf("amount must be a JSON string: %w", err)
	}
	v, err := ParseAmount(s)
	if err != nil {
		return err
	}
	*a = v
	return nil
}

// Kind says what an Entry's Key names.
type Kind string

const (
	KindPerson  Kind = "person"
	KindGroup   Kind = "group"
	KindDefault Kind = "default"
)

// Entry is one stored limit. A nil Limit is an entry that says "no limit".
type Entry struct {
	Kind  Kind    `json:"kind"`
	Key   string  `json:"key"`            // subject, group, or "" for default
	Name  string  `json:"name,omitempty"` // username, display only
	Limit *Amount `json:"limit"`          // null: no limit
}

// Set is every stored limit. Groups and People are keyed by Entry.Key.
type Set struct {
	Default *Entry           `json:"default,omitempty"`
	Groups  map[string]Entry `json:"groups,omitempty"`
	People  map[string]Entry `json:"people,omitempty"`
}

// Effective is the limit that applies to a caller and where it came from.
type Effective struct {
	Limit  *Amount // nil: no limit
	Source string  // person, group, default, none
	Key    string
}

// Effective returns the person's own entry if there is one; else the highest
// entry among the caller's groups, where "no limit" is higher than any
// amount; else the default entry; else none (no limit). Group names on both
// sides are normalised with form, the rule the key manager uses for model
// access. Equal group limits resolve to the smallest stored key.
func (s Set) Effective(subject string, groups []string, form oidc.GroupForm) Effective {
	if subject != "" {
		if e, ok := s.People[subject]; ok {
			return Effective{Limit: e.Limit, Source: string(KindPerson), Key: subject}
		}
	}

	member := make(map[string]struct{}, len(groups))
	for _, g := range groups {
		if n := form.Normalize(g); n != "" {
			member[n] = struct{}{}
		}
	}
	var best *Effective
	for key, e := range s.Groups {
		n := form.Normalize(key)
		if n == "" {
			continue
		}
		if _, ok := member[n]; !ok {
			continue
		}
		if best == nil || higher(e.Limit, best.Limit) || (equal(e.Limit, best.Limit) && key < best.Key) {
			best = &Effective{Limit: e.Limit, Source: string(KindGroup), Key: key}
		}
	}
	if best != nil {
		return *best
	}

	if s.Default != nil {
		return Effective{Limit: s.Default.Limit, Source: string(KindDefault)}
	}
	return Effective{Source: "none"}
}

// higher reports whether a is a higher limit than b (nil is no limit).
func higher(a, b *Amount) bool {
	switch {
	case a == nil:
		return b != nil
	case b == nil:
		return false
	}
	return a.Cmp(*b) > 0
}

func equal(a, b *Amount) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return a.Cmp(*b) == 0
}

// Period returns the first instant of now's calendar month in UTC and of the
// next month.
func Period(now time.Time) (start, end time.Time) {
	u := now.UTC()
	start = time.Date(u.Year(), u.Month(), 1, 0, 0, 0, 0, time.UTC)
	return start, start.AddDate(0, 1, 0)
}

// Over reports whether spent has reached limit: spent >= *limit. A nil limit
// is never over; a limit of 0 is over from the first call.
func Over(spent Amount, limit *Amount) bool {
	return limit != nil && spent.Cmp(*limit) >= 0
}
