package openmeter_test

import (
	"testing"
	"time"

	"github.com/nebari-dev/llm-serving-pack/usage-console/server/internal/openmeter"
)

// Pricing lists every model a resource served in the last 30 days, says
// which have no price and why, and shows the price that applies to the rest.
func TestPricingSaysWhatHasNoPriceAndWhy(t *testing.T) {
	f := &fakeOpenMeter{
		cost: map[string]float64{"mock/small": 0.001},
		overrides: []map[string]any{
			price("mock", "mock/small", now.Add(-24*time.Hour), map[string]string{"input_per_token": "0.000003", "output_per_token": "0.000015"}),
		},
		prices: []map[string]any{
			price("bedrock", "amazon.nova-2-lite", now.Add(-48*time.Hour), map[string]string{"input_per_token": "0.00000033", "output_per_token": "0.00000275"}),
		},
	}
	// Priced by a manual price.
	f.request("a1", now.Add(-2*time.Hour), alice("mock/small", "key-a1", "api_key"), map[string]int{"input": 10, "output": 10})
	// A catch-all resource called with a model OpenMeter has no price for.
	f.request("a2", now.Add(-time.Hour), alice("mock/unknown", "key-a1", "api_key"), map[string]int{"input": 4})
	f.request("a3", now.Add(-time.Hour), alice("mock/unknown", "key-a1", "api_key"), map[string]int{"input": 4})
	// A resource with no priced feature.
	selfhosted := bob("qwen3-32b", "key-b1")
	selfhosted["model_resource"] = "qwen3-32b"
	f.request("b1", now.Add(-time.Hour), selfhosted, map[string]int{"input": 3, "output": 6})
	// Older than 30 days: not listed.
	f.request("old", now.Add(-31*24*time.Hour), alice("mock/ancient", "key-a1", "api_key"), map[string]int{"input": 1})

	p := get[openmeter.Pricing](t, newAPI(t, f), "/pricing")

	if p.To != now.UnixMilli() || p.From != now.Add(-30*24*time.Hour).UnixMilli() {
		t.Fatalf("window %d..%d", p.From, p.To)
	}
	if len(p.Models) != 3 {
		t.Fatalf("got %d models, want 3: %+v", len(p.Models), p.Models)
	}
	// Unpriced first, most unpriced requests first.
	unknown, qwen, small := p.Models[0], p.Models[1], p.Models[2]
	if unknown.Model != "mock/unknown" || unknown.Resource != "mock-provider" || unknown.Provider != "mock" ||
		unknown.Unpriced != 2 || unknown.Reason != "no_price" || unknown.Price != nil {
		t.Fatalf("unknown model %+v", unknown)
	}
	if qwen.Model != "qwen3-32b" || qwen.Provider != "" || qwen.Unpriced != 1 || qwen.Reason != "no_feature" || qwen.Price != nil {
		t.Fatalf("resource with no feature %+v", qwen)
	}
	if small.Model != "mock/small" || small.Unpriced != 0 || small.Reason != "" || small.SpendUSD != 0.02 || small.Tokens != 20 || small.Requests != 1 {
		t.Fatalf("priced model %+v", small)
	}
	pr := small.Price
	if pr == nil || pr.Source != "manual" || pr.EffectiveFrom != now.Add(-24*time.Hour).UnixMilli() ||
		pr.PerMillionUSD["input"] != 3 || pr.PerMillionUSD["output"] != 15 || len(pr.PerMillionUSD) != 2 {
		t.Fatalf("price %+v", pr)
	}
}

// A synced price says so.
func TestPricingNamesASyncedPrice(t *testing.T) {
	f := &fakeOpenMeter{
		cost: map[string]float64{"amazon.nova-2-lite": 0.000001},
		prices: []map[string]any{
			price("bedrock", "amazon.nova-2-lite", now.Add(-48*time.Hour), map[string]string{"input_per_token": "0.00000033", "output_per_token": "0.00000275"}),
		},
	}
	nova := alice("amazon.nova-2-lite", "key-a2", "api_key")
	nova["model_resource"] = "bedrock"
	f.request("n1", now.Add(-time.Minute), nova, map[string]int{"input": 1000, "output": 100})

	p := get[openmeter.Pricing](t, newAPI(t, f), "/pricing")
	if len(p.Models) != 1 || p.Models[0].Price == nil {
		t.Fatalf("models %+v", p.Models)
	}
	m := p.Models[0]
	if m.Reason != "" || m.Price.Source != "synced" || m.Price.PerMillionUSD["input"] != 0.33 || m.Price.PerMillionUSD["output"] != 2.75 {
		t.Fatalf("model %+v price %+v", m, m.Price)
	}
}

// With nothing served, the list is empty, not null.
func TestPricingWithNoUsage(t *testing.T) {
	p := get[map[string]any](t, newAPI(t, &fakeOpenMeter{}), "/pricing")
	if ms, ok := p["models"].([]any); !ok || len(ms) != 0 {
		t.Fatalf("models %v, want []", p["models"])
	}
}
