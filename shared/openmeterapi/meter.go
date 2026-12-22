package openmeterapi

import (
	"context"
	"net/url"
	"time"
)

// RequestsMeter is the slug of the meter that counts gateway requests.
const RequestsMeter = "llm_requests"

// Getter is the call QueryMeter makes; *Client is one.
type Getter interface {
	Get(ctx context.Context, path string, q url.Values, out any) error
}

// MeterQuery is what to read from a meter, over [From, To).
type MeterQuery struct {
	From, To time.Time
	// WindowSize splits the span into MINUTE, HOUR, DAY or MONTH windows.
	// Empty: one total for the span.
	WindowSize string
	// GroupBy are the meter's groupBy keys to split the values by.
	GroupBy []string
	// Filter keeps only events whose groupBy key has the given value.
	Filter map[string]string
}

// MeterRow is one value of a meter query.
type MeterRow struct {
	// GroupBy is the row's value of each groupBy key; "" when the event had
	// none.
	GroupBy     map[string]string `json:"groupBy"`
	Value       float64           `json:"value"`
	WindowStart time.Time         `json:"windowStart"`
}

// QueryMeter reads the meter named slug.
func QueryMeter(ctx context.Context, c Getter, slug string, q MeterQuery) ([]MeterRow, error) {
	v := url.Values{
		"from": {q.From.UTC().Format(time.RFC3339)},
		"to":   {q.To.UTC().Format(time.RFC3339)},
	}
	if q.WindowSize != "" {
		v.Set("windowSize", q.WindowSize)
	}
	if len(q.GroupBy) > 0 {
		v["groupBy"] = q.GroupBy
	}
	for key, value := range q.Filter {
		v.Set("filterGroupBy["+key+"]", value)
	}
	// A null groupBy value decodes to "".
	var out struct {
		Data []MeterRow `json:"data"`
	}
	if err := c.Get(ctx, "/api/v1/meters/"+url.PathEscape(slug)+"/query", v, &out); err != nil {
		return nil, err
	}
	return out.Data, nil
}
