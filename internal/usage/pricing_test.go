package usage

import (
	"math"
	"testing"
)

// TestPriceForExactModels is the regression test for the prefix fallback:
// claude-opus-4-6 was priced as claude-opus-4 ($15/$75) instead of its
// own $5/$25. A model matches its own entry, with or without a dated
// snapshot suffix; any other model has no price (ADR 0022).
func TestPriceForExactModels(t *testing.T) {
	for model, want := range map[string]float64{
		"claude-opus-4-6":            5,
		"claude-opus-4-7":            5,
		"claude-opus-4-8":            5,
		"claude-opus-4-5-20251101":   5,
		"claude-opus-4-5@20251101":   5, // Vertex's snapshot separator
		"claude-opus-4-1-20250805":   15,
		"claude-opus-4-20250514":     15,
		"claude-opus-5":              5,
		"claude-opus-5-5":            4,
		"claude-sonnet-4-20250514":   3,
		"claude-sonnet-4-5-20250929": 3,
		"claude-sonnet-4-6":          3,
		"claude-sonnet-5":            2,
		"claude-sonnet-5-5":          2,
		"claude-haiku-4-5-20251001":  1,
		"claude-haiku-5-5":           0.10,
		"claude-fable-5-2":           8,
		"claude-mythos-5-1":          10,
		"claude-3-5-haiku-20241022":  0.8,
	} {
		p, ok := PriceFor(model)
		if !ok || p.Input != want {
			t.Errorf("%s: input $%v (priced %v), want $%v", model, p.Input, ok, want)
		}
	}
	for _, model := range []string{
		"claude-opus-4-9",                            // a later 4.x without an entry
		"claude-opus-4-6-1",                          // not a dated snapshot
		"claude-opus-4-5-x",                          // not a dated snapshot
		"claude-opus-4-2025",                         // a short date is not a snapshot
		"claude-sonnet-4-7",                          // a later 4.x without an entry
		"claude-opus",                                // no version
		"us.anthropic.claude-opus-4-5-20251101-v1:0", // Bedrock bills its own prices
		"",
	} {
		if p, ok := PriceFor(model); ok {
			t.Errorf("%q must be unpriced, got %+v", model, p)
		}
	}
}

func TestRequestCost(t *testing.T) {
	near := func(got, want float64) bool { return math.Abs(got-want) < 1e-12 }
	// Standard models read the cache at 0.1x input and write it at 1.25x.
	sonnet, _ := PriceFor("claude-sonnet-4-6")
	if got := sonnet.Cost(Tokens{Input: 1e6, Output: 1e6, CacheRead: 1e6, CacheWrite: 1e6}); !near(got, 3+15+0.3+3.75) {
		t.Fatalf("sonnet 4.6: %v", got)
	}
	// Opus 5.5 and Sonnet 5.5 read it at 0.05x, Fable 5.1/5.2 at 0.025x,
	// as the pricing page lists them.
	for model, read := range map[string]float64{"claude-opus-5-5": 0.20, "claude-sonnet-5-5": 0.10, "claude-fable-5-2": 0.20, "claude-fable-5-1": 0.25, "claude-fable-5": 1} {
		p, _ := PriceFor(model)
		if got := p.Cost(Tokens{CacheRead: 1e6}); !near(got, read) {
			t.Errorf("%s cache read: %v, want %v", model, got, read)
		}
	}
	// A 1-hour cache write costs 2x input on every model, the long-prompt
	// tier included; the rest of the writes are 5-minute ones.
	if got := sonnet.Cost(Tokens{CacheWrite: 1e6, CacheWrite1h: 250_000}); !near(got, 0.75*3.75+0.25*6) {
		t.Fatalf("sonnet 4.6 mixed writes: %v", got)
	}
	for model, write1h := range map[string]float64{"claude-fable-5-2": 16, "claude-opus-5-5": 8, "claude-haiku-5-5": 0.20} {
		p, _ := PriceFor(model)
		if got := p.Cost(Tokens{CacheWrite: 100_000, CacheWrite1h: 100_000}); !near(got, write1h/10) {
			t.Errorf("%s 1-hour write: %v, want %v", model, got, write1h/10)
		}
	}
	// Haiku 5.5 prices a request by its prompt: over 100,000 tokens of
	// input, cache reads and cache writes, every token of it pays more.
	haiku, _ := PriceFor("claude-haiku-5-5")
	if got := haiku.Cost(Tokens{Input: 60_000, Output: 1000, CacheRead: 40_000}); !near(got, (60_000*0.10+1000*0.50+40_000*0.01)/1e6) {
		t.Fatalf("haiku 5.5 at the threshold: %v", got)
	}
	if got := haiku.Cost(Tokens{Input: 60_000, Output: 1000, CacheRead: 40_000, CacheWrite: 1}); !near(got, (60_000*0.50+1000*2.50+40_000*0.05+1*0.625)/1e6) {
		t.Fatalf("haiku 5.5 over the threshold: %v", got)
	}
	if got := haiku.Cost(Tokens{Input: 100_000, CacheWrite: 1000, CacheWrite1h: 1000}); !near(got, (100_000*0.50+1000*1.0)/1e6) {
		t.Fatalf("haiku 5.5 1-hour write over the threshold: %v", got)
	}
}
