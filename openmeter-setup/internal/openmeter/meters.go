package openmeter

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"net"
	"net/http"
	"net/url"
	"slices"
	"strings"
	"syscall"

	"github.com/nebari-dev/llm-serving-pack/shared/openmeterapi"
)

// Meter is one of OpenMeter's meters as its config file declares it (the
// chart's config.yaml, "meters").
type Meter struct {
	Slug          string            `json:"slug"`
	Description   string            `json:"description,omitempty"`
	EventType     string            `json:"eventType"`
	Aggregation   string            `json:"aggregation"`
	ValueProperty string            `json:"valueProperty,omitempty"`
	GroupBy       map[string]string `json:"groupBy"`
}

// MetersResult is what UpdateMeters did.
type MetersResult struct {
	// APIAbsent: OpenMeter's API is not installed yet (its name does not
	// resolve, or nothing answers behind it), so there was nothing to update.
	APIAbsent bool
	// Updated lists, in config order, the meters whose groupBy gained keys.
	Updated []string
}

// storedMeter is a meter as GET /api/v1/meters/{slug} answers.
type storedMeter struct {
	Name          *string           `json:"name"`
	Description   *string           `json:"description"`
	EventType     string            `json:"eventType"`
	Aggregation   string            `json:"aggregation"`
	ValueProperty *string           `json:"valueProperty"`
	GroupBy       map[string]string `json:"groupBy"`
	Metadata      json.RawMessage   `json:"metadata"`
}

// meterUpdate is the body of PUT /api/v1/meters/{slug}. OpenMeter sets the
// name and metadata to what it is sent (a name left out becomes the slug,
// metadata left out is cleared), so the stored ones go back with the
// description.
type meterUpdate struct {
	Name        *string           `json:"name,omitempty"`
	Description *string           `json:"description,omitempty"`
	GroupBy     map[string]string `json:"groupBy"`
	Metadata    json.RawMessage   `json:"metadata,omitempty"`
}

// UpdateMeters brings OpenMeter's stored meters up to meters before a new
// config reaches it. OpenMeter (v1.0.0-beta.234) only creates a config meter
// that is missing, and its API refuses to start when a stored one differs
// from the config ("group by mismatch"); adding groupBy keys through the API
// is allowed and keeps every event already recorded.
//
// For each meter: one not stored yet is left for OpenMeter to create; one
// whose stored groupBy is a strict subset of the config's gets the config's
// groupBy (PUT /api/v1/meters/{slug}); one that already matches is left
// alone. Any other difference (a groupBy key removed or with another JSON
// path, another aggregation, event type or value property) is an error
// naming the meter and the difference, and then no meter is changed.
//
// When the first request finds no API (the name does not resolve, or the
// connection is refused, as for a Service with no endpoints), the result is
// APIAbsent and no error: a first install has no meters to update.
func UpdateMeters(ctx context.Context, c *Client, meters []Meter) (MetersResult, error) {
	var (
		res     MetersResult
		updates []meterUpdate
		slugs   []string
		diffs   []error
	)
	for i, m := range meters {
		var s storedMeter
		err := c.Get(ctx, "/api/v1/meters/"+url.PathEscape(m.Slug), nil, &s)
		switch {
		case i == 0 && apiAbsent(err):
			return MetersResult{APIAbsent: true}, nil
		case errors.Is(err, openmeterapi.ErrNotFound):
			continue
		case err != nil:
			return MetersResult{}, fmt.Errorf("meter %s: %w", m.Slug, err)
		}
		missing, err := compareMeter(m, s)
		if err != nil {
			diffs = append(diffs, err)
			continue
		}
		if !missing {
			continue
		}
		updates = append(updates, meterUpdate{Name: s.Name, Description: s.Description, GroupBy: m.GroupBy, Metadata: nullAsNone(s.Metadata)})
		slugs = append(slugs, m.Slug)
	}
	if len(diffs) > 0 {
		return MetersResult{}, errors.Join(diffs...)
	}
	for i, u := range updates {
		if err := c.Do(ctx, http.MethodPut, "/api/v1/meters/"+url.PathEscape(slugs[i]), nil, u, nil); err != nil {
			return res, fmt.Errorf("meter %s: add groupBy keys: %w", slugs[i], err)
		}
		res.Updated = append(res.Updated, slugs[i])
	}
	return res, nil
}

// compareMeter reports whether the stored meter s lacks groupBy keys of the
// config meter m, or an error naming every other difference.
func compareMeter(m Meter, s storedMeter) (bool, error) {
	var d []string
	if s.Aggregation != m.Aggregation {
		d = append(d, fmt.Sprintf("aggregation is %q in OpenMeter, %q in the config", s.Aggregation, m.Aggregation))
	}
	if s.EventType != m.EventType {
		d = append(d, fmt.Sprintf("event type is %q in OpenMeter, %q in the config", s.EventType, m.EventType))
	}
	if sv := deref(s.ValueProperty); sv != m.ValueProperty {
		d = append(d, fmt.Sprintf("value property is %q in OpenMeter, %q in the config", sv, m.ValueProperty))
	}
	for _, k := range slices.Sorted(maps.Keys(s.GroupBy)) {
		want, ok := m.GroupBy[k]
		switch {
		case !ok:
			d = append(d, fmt.Sprintf("groupBy key %s (%s) is in OpenMeter but not in the config", k, s.GroupBy[k]))
		case want != s.GroupBy[k]:
			d = append(d, fmt.Sprintf("groupBy key %s is %q in OpenMeter, %q in the config", k, s.GroupBy[k], want))
		}
	}
	if len(d) > 0 {
		return false, fmt.Errorf("meter %s differs from the config in more than added groupBy keys, which this upgrade cannot change: %s",
			m.Slug, strings.Join(d, "; "))
	}
	return len(m.GroupBy) > len(s.GroupBy), nil
}

// apiAbsent reports whether err says nothing serves OpenMeter's API: its
// host name does not resolve (no Service), or the connection is refused (a
// Service with no endpoints, which kube-proxy rejects).
func apiAbsent(err error) bool {
	if err == nil {
		return false
	}
	var dns *net.DNSError
	if errors.As(err, &dns) && dns.IsNotFound {
		return true
	}
	return errors.Is(err, syscall.ECONNREFUSED)
}

func deref(p *string) string {
	if p == nil {
		return ""
	}
	return *p
}

// nullAsNone is raw, or nothing when raw is empty or JSON null.
func nullAsNone(raw json.RawMessage) json.RawMessage {
	if len(raw) == 0 || string(raw) == "null" {
		return nil
	}
	return raw
}
