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
	"os"
	"slices"
	"strings"
	"syscall"
	"time"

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
	// resolve), so there was nothing to update.
	APIAbsent bool
	// APIRefused: the API's connection was refused for as long as Retry
	// allowed (a Service with no endpoints: not installed yet, or its pod
	// down), so the stored meters were NOT checked.
	APIRefused bool
	// Updated lists, in config order, the meters whose groupBy gained keys.
	Updated []string
}

// Retry is how long UpdateMeters keeps retrying when the API's connection
// is refused, and how long it waits between tries.
type Retry struct {
	For   time.Duration
	Every time.Duration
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
// When the API's name does not resolve (no Service), the result is
// APIAbsent at once and no error: a first install has no meters to update.
// That holds when the lookup fails with another DNS error too, if the
// cluster's DNS says the Service's fully qualified name does not exist.
// When its connection is refused (a Service with no endpoints: not
// installed yet, or the API pod restarting), the first request is retried
// every retry.Every for retry.For; if it is still refused then, the result
// is APIRefused and no error, and nothing was checked.
func UpdateMeters(ctx context.Context, c *Client, meters []Meter, retry Retry) (MetersResult, error) {
	if len(meters) > 0 {
		refused, absent, err := waitForAPI(ctx, c, meters[0].Slug, retry)
		switch {
		case err != nil:
			return MetersResult{}, err
		case absent:
			return MetersResult{APIAbsent: true}, nil
		case refused:
			return MetersResult{APIRefused: true}, nil
		}
	}
	var (
		res     MetersResult
		updates []meterUpdate
		slugs   []string
		diffs   []error
	)
	for _, m := range meters {
		var s storedMeter
		err := c.Get(ctx, "/api/v1/meters/"+url.PathEscape(m.Slug), nil, &s)
		switch {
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

// waitForAPI GETs the meter slug until the connection is not refused, for
// at most retry.For. It reports refused when that time ran out, and absent
// at once when the API's host name does not resolve (no Service), whether
// the lookup says so itself or, for any other DNS error, the cluster name
// says so (see notInCluster). Any other answer or error (a 404 or a 5xx
// too) is left for UpdateMeters to read again and judge.
func waitForAPI(ctx context.Context, c *Client, slug string, retry Retry) (refused, absent bool, err error) {
	deadline := time.Now().Add(retry.For)
	for {
		getErr := c.Get(ctx, "/api/v1/meters/"+url.PathEscape(slug), nil, nil)
		var dns *net.DNSError
		switch {
		case errors.As(getErr, &dns) && (dns.IsNotFound || notInCluster(ctx, dns.Name)):
			return false, true, nil
		case !errors.Is(getErr, syscall.ECONNREFUSED):
			return false, false, nil
		case !time.Now().Before(deadline):
			return true, false, nil
		}
		select {
		case <-ctx.Done():
			return false, false, fmt.Errorf("waiting for OpenMeter's API: %w", ctx.Err())
		case <-time.After(min(retry.Every, time.Until(deadline))):
		}
	}
}

// resolvConf and lookupHost are the pod's resolver config and lookup;
// tests replace them.
var (
	resolvConf = "/etc/resolv.conf"
	lookupHost = net.DefaultResolver.LookupHost
)

// notInCluster reports whether the cluster's DNS says the Service host does
// not exist. A short name like the chart's goes through the pod's search
// list, and the last try is the bare name, which CoreDNS sends upstream; an
// upstream that answers it SERVFAIL makes the lookup fail with "server
// misbehaving" rather than "no such host" when the Service is missing. So
// this looks up the fully qualified, rooted name instead,
// <host>.<namespace>.svc.<cluster domain>., which only CoreDNS answers. The
// kubelet writes <namespace>.svc.<cluster domain> as the first search
// domain; without one of that shape (not in a pod), or for a host that is
// not one label, it reports false.
func notInCluster(ctx context.Context, host string) bool {
	if host == "" || strings.Contains(host, ".") || strings.Contains(host, ":") {
		return false
	}
	conf, err := os.ReadFile(resolvConf)
	if err != nil {
		return false
	}
	var search string
	for _, line := range strings.Split(string(conf), "\n") {
		if f := strings.Fields(line); len(f) > 1 && f[0] == "search" {
			search = f[1]
		}
	}
	if !strings.Contains(search, ".svc.") {
		return false
	}
	_, err = lookupHost(ctx, host+"."+strings.TrimSuffix(search, ".")+".")
	var dns *net.DNSError
	return errors.As(err, &dns) && dns.IsNotFound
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
