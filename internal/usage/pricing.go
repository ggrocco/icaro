package usage

import "strings"

// Price is a model's list price in USD per million tokens.
type Price struct {
	Input, Output float64
	// CacheRead is the price of a cache hit; zero means the standard 0.1x
	// of Input. Cache writes cost 1.25x Input for the 5-minute duration
	// and 2x for the 1-hour one, on every model.
	CacheRead float64
	// Long, when set, replaces the price of a request whose prompt (its
	// input, cache-read and cache-write tokens) is over LongOver tokens.
	LongOver int64
	Long     *Price
}

// Cache tokens are billed relative to input: writes at 1.25x for the
// 5-minute duration and 2x for the 1-hour one, reads at 0.1x unless the
// entry says otherwise.
const (
	cacheWriteFactor   = 1.25
	cacheWrite1hFactor = 2
	cacheReadFactor    = 0.10
)

// Tokens is one request's usage. CacheWrite counts every cache-write
// token; CacheWrite1h is the part of it written to the 1-hour cache.
type Tokens struct {
	Input, Output, CacheRead, CacheWrite, CacheWrite1h int64
}

// Prices maps model ids to list prices, copied from the provider's public
// pricing page (platform.claude.com/docs/en/about-claude/pricing, read
// 2026-11-28). They are ESTIMATES: they ignore discounts, batch and fast
// mode, data residency and plan subscriptions, so a cost computed from
// them is labelled an estimate everywhere. A model
// matches only its own entry (PriceFor); models not listed get no cost.
var Prices = map[string]Price{
	"claude-fable-5-2":  {Input: 8, Output: 40, CacheRead: 0.20},
	"claude-mythos-5-2": {Input: 8, Output: 40, CacheRead: 0.20},
	"claude-fable-5-1":  {Input: 10, Output: 50, CacheRead: 0.25},
	"claude-mythos-5-1": {Input: 10, Output: 50, CacheRead: 0.25},
	"claude-fable-5":    {Input: 10, Output: 50},
	"claude-mythos-5":   {Input: 10, Output: 50},
	"claude-opus-5-5":   {Input: 4, Output: 20, CacheRead: 0.20},
	"claude-opus-5":     {Input: 5, Output: 25},
	"claude-opus-4-8":   {Input: 5, Output: 25},
	"claude-opus-4-7":   {Input: 5, Output: 25},
	"claude-opus-4-6":   {Input: 5, Output: 25},
	"claude-opus-4-5":   {Input: 5, Output: 25},
	"claude-opus-4-1":   {Input: 15, Output: 75},
	"claude-opus-4":     {Input: 15, Output: 75},
	"claude-sonnet-5-5": {Input: 2, Output: 10, CacheRead: 0.10},
	"claude-sonnet-5":   {Input: 2, Output: 10},
	"claude-sonnet-4-6": {Input: 3, Output: 15},
	"claude-sonnet-4-5": {Input: 3, Output: 15},
	"claude-sonnet-4":   {Input: 3, Output: 15},
	"claude-haiku-5-5":  {Input: 0.10, Output: 0.50, LongOver: 100_000, Long: &Price{Input: 0.50, Output: 2.50}},
	"claude-haiku-4-5":  {Input: 1, Output: 5},
	// Retired; their last list prices, for old transcripts.
	"claude-3-7-sonnet": {Input: 3, Output: 15},
	"claude-3-5-sonnet": {Input: 3, Output: 15},
	"claude-3-5-haiku":  {Input: 0.8, Output: 4},
}

// PriceFor returns a model's entry: its own id, or a dated snapshot of it
// (claude-opus-4-5-20251101, or claude-opus-4-5@20251101 on Vertex). It
// never falls back to a related entry: claude-opus-4-6 is not
// claude-opus-4, and a version without an entry has no price (ADR 0022).
func PriceFor(model string) (Price, bool) {
	p, ok := Prices[model]
	if !ok {
		p, ok = Prices[withoutSnapshot(model)]
	}
	return p, ok
}

// withoutSnapshot strips a trailing -YYYYMMDD or @YYYYMMDD snapshot date.
func withoutSnapshot(model string) string {
	i := strings.LastIndexAny(model, "-@")
	if i < 0 || len(model)-i-1 != 8 {
		return model
	}
	for _, c := range model[i+1:] {
		if c < '0' || c > '9' {
			return model
		}
	}
	return model[:i]
}

// Cost prices one request's tokens. A request is priced on its own: a
// long-prompt price applies to every token of a request over the
// threshold, so usage is priced per response, then summed. The 1-hour
// share of the cache writes is taken as reported but never as more than
// all of them; the rest are 5-minute writes.
func (p Price) Cost(t Tokens) float64 {
	if p.Long != nil && t.Input+t.CacheRead+t.CacheWrite > p.LongOver {
		return p.Long.Cost(t)
	}
	read := p.CacheRead
	if read == 0 {
		read = p.Input * cacheReadFactor
	}
	hour := min(max(t.CacheWrite1h, 0), t.CacheWrite)
	return (float64(t.Input)*p.Input +
		float64(t.Output)*p.Output +
		float64(t.CacheWrite-hour)*p.Input*cacheWriteFactor +
		float64(hour)*p.Input*cacheWrite1hFactor +
		float64(t.CacheRead)*read) / 1e6
}
