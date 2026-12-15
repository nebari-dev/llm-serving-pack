// Package spend answers what each subject has spent, as OpenMeter prices it.
// It is the only place the limit checker and the key manager's "my limit"
// route compute spend.
package spend

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"time"

	"github.com/nebari-dev/llm-serving-pack/shared/limits"
	"github.com/nebari-dev/llm-serving-pack/shared/openmeterapi"
)

// Feature is an OpenMeter feature. Priced is true when OpenMeter prices it
// by an LLM unit cost, so its cost query answers dollars.
type Feature struct {
	ID     string
	Priced bool
}

// Costs reads feature costs.
type Costs interface {
	Features(ctx context.Context) ([]Feature, error)
	// BySubject is the feature's cost in [from, to) per `subject` dimension
	// value. Rows with no subject (events from before the dimension) are
	// under "".
	BySubject(ctx context.Context, featureID string, from, to time.Time) (map[string]limits.Amount, error)
}

// All sums every priced feature's cost per subject. The "" subject (spend
// from before the dimension existed, or with no subject) is not a person and
// is left out, so Total can never count it.
func All(ctx context.Context, c Costs, from, to time.Time) (map[string]limits.Amount, error) {
	fs, err := c.Features(ctx)
	if err != nil {
		return nil, err
	}
	total := map[string]limits.Amount{}
	for _, f := range fs {
		if !f.Priced {
			continue
		}
		by, err := c.BySubject(ctx, f.ID, from, to)
		if err != nil {
			return nil, err
		}
		for subject, a := range by {
			if subject == "" {
				continue
			}
			total[subject] = total[subject].Add(a)
		}
	}
	return total, nil
}

// Total is one subject's sum, for the "my limit" route; zero when the
// subject has no spend.
func Total(ctx context.Context, c Costs, subject string, from, to time.Time) (limits.Amount, error) {
	all, err := All(ctx, c, from, to)
	if err != nil {
		return limits.Amount{}, err
	}
	return all[subject], nil
}

// Row is one group of a feature's cost: the value of each dimension it was
// grouped by ("" for a row with no value) and its cost.
type Row struct {
	Dimensions map[string]string
	Cost       limits.Amount
}

// Grouper reads feature costs grouped by any dimensions the meters carry.
type Grouper interface {
	Features(ctx context.Context) ([]Feature, error)
	// Grouped is the feature's cost in [from, to) grouped by dims. Rows with
	// no cost are left out.
	Grouped(ctx context.Context, featureID string, from, to time.Time, dims []string) ([]Row, error)
}

// ErrNoSubject is asking for the spend of the empty subject, which is no
// person: it holds unattributed spend.
var ErrNoSubject = errors.New("spend: no subject")

// Subject is one subject's spend in [from, to), over every priced feature,
// grouped by dims as well as by subject and holding only the subject's own
// rows. Its costs add up to Total for the same subject and period. It is
// the only place a person's spend is broken down, so no caller can filter
// on anything but the subject it was given.
func Subject(ctx context.Context, g Grouper, subject string, from, to time.Time, dims []string) ([]Row, error) {
	if subject == "" {
		return nil, ErrNoSubject
	}
	fs, err := g.Features(ctx)
	if err != nil {
		return nil, err
	}
	by := append([]string{"subject"}, dims...)
	var out []Row
	for _, f := range fs {
		if !f.Priced {
			continue
		}
		rows, err := g.Grouped(ctx, f.ID, from, to, by)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			if r.Dimensions["subject"] != subject {
				continue
			}
			out = append(out, r)
		}
	}
	return out, nil
}

// OpenMeter is the production Costs, over OpenMeter's v3 API.
type OpenMeter struct{ client *openmeterapi.Client }

// NewOpenMeter returns Costs over c.
func NewOpenMeter(c *openmeterapi.Client) *OpenMeter { return &OpenMeter{client: c} }

// Features lists every feature; Priced marks those with an LLM unit cost.
func (o *OpenMeter) Features(ctx context.Context) ([]Feature, error) {
	type apiFeature struct {
		ID       string `json:"id"`
		UnitCost *struct {
			Type string `json:"type"`
		} `json:"unit_cost"`
	}
	raw, err := openmeterapi.ListAll[apiFeature](ctx, o.client, "/api/v3/openmeter/features", nil)
	if err != nil {
		return nil, fmt.Errorf("spend: list features: %w", sanitize(err))
	}
	out := make([]Feature, 0, len(raw))
	for _, f := range raw {
		out = append(out, Feature{ID: f.ID, Priced: f.UnitCost != nil && f.UnitCost.Type == "llm"})
	}
	return out, nil
}

// BySubject runs the feature's cost query for [from, to) grouped by subject.
func (o *OpenMeter) BySubject(ctx context.Context, featureID string, from, to time.Time) (map[string]limits.Amount, error) {
	rows, err := o.Grouped(ctx, featureID, from, to, []string{"subject"})
	if err != nil {
		return nil, err
	}
	res := map[string]limits.Amount{}
	for _, r := range rows {
		subject := r.Dimensions["subject"]
		res[subject] = res[subject].Add(r.Cost)
	}
	return res, nil
}

// Grouped runs the feature's cost query for [from, to) grouped by dims.
func (o *OpenMeter) Grouped(ctx context.Context, featureID string, from, to time.Time, dims []string) ([]Row, error) {
	body := map[string]any{
		"from":                from.UTC().Format(time.RFC3339),
		"to":                  to.UTC().Format(time.RFC3339),
		"group_by_dimensions": dims,
	}
	var out struct {
		Data []struct {
			Cost       *string            `json:"cost"`
			Dimensions map[string]*string `json:"dimensions"`
		} `json:"data"`
	}
	path := "/api/v3/openmeter/features/" + url.PathEscape(featureID) + "/cost/query"
	if err := o.client.Do(ctx, "POST", path, nil, body, &out); err != nil {
		return nil, fmt.Errorf("spend: cost of feature %q: %w", featureID, sanitize(err))
	}
	res := make([]Row, 0, len(out.Data))
	for _, r := range out.Data {
		if r.Cost == nil {
			continue
		}
		a, err := limits.ParseAmount(*r.Cost)
		if err != nil {
			return nil, fmt.Errorf("spend: cost of feature %q: bad amount: %w", featureID, err)
		}
		d := make(map[string]string, len(dims))
		for _, k := range dims {
			if v := r.Dimensions[k]; v != nil {
				d[k] = *v
			}
		}
		res = append(res, Row{Dimensions: d, Cost: a})
	}
	return res, nil
}

// sanitize drops an OpenMeter answer body from an error, keeping the status.
func sanitize(err error) error {
	var se *openmeterapi.StatusError
	if errors.As(err, &se) {
		return fmt.Errorf("openmeter answered %s", se.StatusText)
	}
	return err
}
