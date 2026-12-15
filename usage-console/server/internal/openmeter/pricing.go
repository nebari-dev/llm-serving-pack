package openmeter

import (
	"cmp"
	"math"
	"net/http"
	"slices"
	"strconv"
)

// Pricing is every model seen in the last 30 days, per model resource, with
// the price OpenMeter applies to it now, and whether its tokens were priced.
type Pricing struct {
	From   int64          `json:"from"`
	To     int64          `json:"to"`
	Models []PricingModel `json:"models"`
}

// PricingModel is one model ID as one model resource served it. A catch-all
// PassthroughModel serves any ID its provider takes, so each ID it was
// called with is its own row.
type PricingModel struct {
	Resource string `json:"resource"`
	Model    string `json:"model"`
	// Provider is the provider of the resource's priced feature, or "" when
	// the resource has none.
	Provider string  `json:"provider"`
	Requests int     `json:"requests"`
	Tokens   int     `json:"tokens"`
	SpendUSD float64 `json:"spendUsd"`
	// Unpriced counts the requests whose tokens no cost query priced, as
	// everywhere else in this API. Over zero, Reason says why.
	Unpriced int `json:"unpriced"`
	// Reason is "no_feature" when the resource has no priced feature, so
	// none of its models can be priced, or "no_price" when OpenMeter has no
	// price for the model under the resource's provider (or the price it has
	// lacks a rate for a token type the model used). "" when all are priced.
	Reason string `json:"reason,omitempty"`
	// Price is the price in effect now, or nil when there is none.
	Price *PricingRate `json:"price"`
}

// PricingRate is a price as OpenMeter applies it.
type PricingRate struct {
	// Source is "manual" for an override (the chart's openmeter.prices) or
	// "synced" for a price from OpenMeter's public price sync.
	Source        string `json:"source"`
	EffectiveFrom int64  `json:"effectiveFrom"` // epoch ms
	// PerMillionUSD is USD per million tokens by token type: input, output,
	// cache_read, cache_write and reasoning, each only when the price has it.
	PerMillionUSD map[string]float64 `json:"perMillionUsd"`
}

// pricing answers GET /pricing: what's priced, at what, and what isn't.
func (s *Server) pricing(r *http.Request) (any, error) {
	ctx := r.Context()
	now := s.Now().UTC()
	from := now.Add(-catalogSpan)
	cells, err := s.usage(ctx, from, now, nil)
	if err != nil {
		return nil, err
	}
	prices, err := s.pricer(ctx)
	if err != nil {
		return nil, err
	}
	by := map[[2]string]*PricingModel{}
	for _, c := range cells {
		if c.Model == "" {
			continue
		}
		k := [2]string{c.Resource, c.Model}
		m := by[k]
		if m == nil {
			m = &PricingModel{Resource: c.Resource, Model: c.Model, Provider: prices.providers[c.Resource]}
			by[k] = m
		}
		m.Requests += c.Requests
		m.Tokens += c.Tokens
		m.SpendUSD += c.USD
		m.Unpriced += c.Unpriced
	}
	out := Pricing{From: from.UnixMilli(), To: now.UnixMilli(), Models: []PricingModel{}}
	for _, m := range by {
		m.SpendUSD = roundUSD(m.SpendUSD)
		if m.Provider != "" {
			pr, err := prices.price(ctx, m.Provider, m.Model)
			if err != nil {
				return nil, err
			}
			m.Price = prices.rate(pr)
		}
		switch {
		case m.Unpriced == 0:
		case m.Provider == "":
			m.Reason = "no_feature"
		default:
			m.Reason = "no_price"
		}
		out.Models = append(out.Models, *m)
	}
	// Unpriced first, most requests first, so what needs a price leads.
	slices.SortFunc(out.Models, func(a, b PricingModel) int {
		return cmp.Or(
			cmp.Compare(b.Unpriced, a.Unpriced),
			cmp.Compare(b.Requests, a.Requests),
			cmp.Compare(a.Resource, b.Resource),
			cmp.Compare(a.Model, b.Model),
		)
	})
	return out, nil
}

// rate is pr as the Pricing page shows it, or nil for no price.
func (p *pricer) rate(pr *Price) *PricingRate {
	if pr == nil {
		return nil
	}
	out := &PricingRate{Source: "synced", EffectiveFrom: pr.EffectiveFrom.UnixMilli(), PerMillionUSD: map[string]float64{}}
	for i := range p.overrides {
		if &p.overrides[i] == pr {
			out.Source = "manual"
		}
	}
	for typ, key := range tokenRate {
		v, ok := pr.Pricing[key]
		if !ok {
			continue
		}
		perToken, err := strconv.ParseFloat(v, 64)
		if err != nil {
			continue
		}
		// Rounded to drop float noise: 0.000003 per token is 3, not 2.9999999999999996.
		out.PerMillionUSD[typ] = math.Round(perToken*1e6*1e6) / 1e6
	}
	return out
}
