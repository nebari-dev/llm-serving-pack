package openmeter

import (
	"context"
	"net/http"
	"net/url"
	"slices"
	"strconv"
	"time"
)

// baseDims are the event fields every usage query groups by; each view sums
// the cells it needs. With the meters' tag dimensions (Server.TagDimensions)
// the queries also group by tagDims.
var (
	baseDims = []string{"team", "user", "api_key", "model", "model_resource"}
	tagDims  = []string{"surface", "agent", "instance"}
)

// dims are the fields this server's usage queries group by.
func (s *Server) dims() []string {
	if s.TagDimensions {
		return slices.Concat(baseDims, tagDims)
	}
	return baseDims
}

// cell is the usage of one combination of dims in one window.
type cell struct {
	Start    time.Time
	Team     string
	User     string
	Key      string
	Model    string
	Resource string
	// Surface, Agent and Instance are the agent tags: empty for usage from
	// before they existed, and for untagged calls.
	Surface  string
	Agent    string
	Instance string
	// Provider is the price feature's provider for Resource.
	Provider string
	USD      float64
	// Unpriced counts the requests that reported tokens when no cost query
	// priced the cell's tokens: USD leaves them out.
	Unpriced int
	Requests int
	Tokens   int
}

func (c cell) dim(name string) string {
	switch name {
	case "team":
		return c.Team
	case "user":
		return c.User
	case "api_key":
		return c.Key
	case "model":
		return c.Model
	case "model_resource":
		return c.Resource
	case "surface":
		return c.Surface
	case "agent":
		return c.Agent
	case "instance":
		return c.Instance
	case "provider":
		return c.Provider
	}
	return ""
}

// meterRow and costRow are OpenMeter's query results.
type meterRow struct {
	GroupBy     map[string]*string `json:"groupBy"`
	Value       float64            `json:"value"`
	WindowStart time.Time          `json:"windowStart"`
}

type costRow struct {
	Cost       *string            `json:"cost"`
	Dimensions map[string]*string `json:"dimensions"`
	From       time.Time          `json:"from"`
}

// window is an OpenMeter window size: meters take MINUTE, HOUR or DAY, cost
// queries the same as an ISO 8601 duration.
type window struct {
	meter, cost string
	size        time.Duration
}

var (
	byMinute = window{"MINUTE", "PT1M", time.Minute}
	byHour   = window{"HOUR", "PT1H", time.Hour}
	byDay    = window{"DAY", "P1D", 24 * time.Hour}
)

func (c *Client) meterQuery(ctx context.Context, slug string, from, to time.Time, w *window, groupBy []string) ([]meterRow, error) {
	q := url.Values{"from": {from.UTC().Format(time.RFC3339)}, "to": {to.UTC().Format(time.RFC3339)}, "groupBy": groupBy}
	if w != nil {
		q.Set("windowSize", w.meter)
	}
	var out struct {
		Data []meterRow `json:"data"`
	}
	return out.Data, c.Get(ctx, "/api/v1/meters/"+slug+"/query", q, &out)
}

func (c *Client) costQuery(ctx context.Context, featureID string, from, to time.Time, w *window, dims []string) ([]costRow, error) {
	body := map[string]any{"from": from.UTC().Format(time.RFC3339), "to": to.UTC().Format(time.RFC3339), "group_by_dimensions": dims}
	if w != nil {
		body["granularity"] = w.cost
	}
	var out struct {
		Data []costRow `json:"data"`
	}
	return out.Data, c.Do(ctx, http.MethodPost, "/api/v3/openmeter/features/"+url.PathEscape(featureID)+"/cost/query", nil, body, &out)
}

// usage is [from, to) as cells, in windows of w (nil: one window). Requests
// and tokens come from the llm_requests and llm_tokens meters, so every model
// resource has both; cost comes from each priced feature's cost query. A
// cell's tokens are unpriced when no cost query priced them: their resource
// has no priced feature, or OpenMeter has no price for their model. Only the
// requests that reported tokens count as unpriced, so a 429 or a cancelled
// stream never does, whatever cell it shares.
func (s *Server) usage(ctx context.Context, from, to time.Time, w *window) ([]cell, error) {
	fs, err := s.Client.Features(ctx)
	if err != nil {
		return nil, err
	}
	providers := providersOf(fs)
	dims := s.dims()
	by := map[string]*cell{}
	var order []string
	at := func(start time.Time, g map[string]*string) *cell {
		if w == nil {
			start = from
		}
		v := func(k string) string {
			if p := g[k]; p != nil {
				return *p
			}
			return ""
		}
		c := cell{Start: start.UTC(), Team: v("team"), User: v("user"), Key: v("api_key"), Model: v("model"), Resource: v("model_resource"), Surface: v("surface"), Agent: v("agent"), Instance: v("instance")}
		c.Provider = providers[c.Resource]
		k := c.Start.String()
		for _, d := range dims {
			k += "\x00" + c.dim(d)
		}
		if by[k] == nil {
			by[k] = &c
			order = append(order, k)
		}
		return by[k]
	}
	// Tokens are read before cost: events only arrive, so a request stored
	// between the reads has cost and no tokens until the next read, never
	// tokens with no price.
	toks, err := s.Client.meterQuery(ctx, "llm_tokens", from, to, w, dims)
	if err != nil {
		return nil, err
	}
	for _, r := range toks {
		at(r.WindowStart, r.GroupBy).Tokens += int(r.Value)
	}
	priced := map[*cell]bool{}
	for _, f := range fs {
		if f.UnitCost == nil || f.UnitCost.Type != "llm" {
			continue
		}
		rows, err := s.Client.costQuery(ctx, f.ID, from, to, w, dims)
		if err != nil {
			return nil, err
		}
		for _, r := range rows {
			c := at(r.From, r.Dimensions)
			if r.Cost == nil {
				continue
			}
			usd, _ := strconv.ParseFloat(*r.Cost, 64)
			c.USD += usd
			priced[c] = true
		}
	}
	reqs, err := s.Client.meterQuery(ctx, "llm_requests", from, to, w, slices.Concat(dims, []string{"usage_reported"}))
	if err != nil {
		return nil, err
	}
	reported := map[*cell]int{}
	for _, r := range reqs {
		c := at(r.WindowStart, r.GroupBy)
		c.Requests += int(r.Value)
		if u := r.GroupBy["usage_reported"]; u == nil || *u != "false" {
			reported[c] += int(r.Value)
		}
	}
	out := make([]cell, 0, len(order))
	for _, k := range order {
		c := by[k]
		if c.Tokens > 0 && !priced[c] {
			c.Unpriced = reported[c]
		}
		out = append(out, *c)
	}
	return out, nil
}
