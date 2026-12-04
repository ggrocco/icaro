package apiclient

import (
	"time"
)

// UsageReport is the usage for one window: the records, the alerts they
// raise, and the settings that produced them.
// It mirrors the JSON of usage.Report.
type UsageReport struct {
	Timezone string        `json:"timezone"`
	Since    time.Time     `json:"since"`
	LimitUSD float64       `json:"daily_limit_usd,omitempty"`
	Records  []UsageRecord `json:"records"`
	Alerts   []UsageAlert  `json:"alerts"`
}

// UsageRecord is usage for one (provider, source, day, model).
// It mirrors the JSON of usage.Record.
type UsageRecord struct {
	Provider         string   `json:"provider"`
	Source           string   `json:"source"`
	Day              string   `json:"day"`
	Model            string   `json:"model"`
	InputTokens      int64    `json:"input_tokens"`
	OutputTokens     int64    `json:"output_tokens"`
	CacheReadTokens  int64    `json:"cache_read_tokens"`
	CacheWriteTokens int64    `json:"cache_write_tokens"`
	Messages         int64    `json:"messages"`
	CostUSD          *float64 `json:"cost_usd_estimate,omitempty"`
	Confidence       string   `json:"confidence"`
	// Error is set on "source unavailable" rows.
	Error string `json:"error,omitempty"`
}

// UsageAlert reports a day whose estimated cost reached the limit.
// It mirrors the JSON of usage.Alert.
type UsageAlert struct {
	Day      string  `json:"day"`
	SpentUSD float64 `json:"spent_usd_estimate"`
	LimitUSD float64 `json:"limit_usd"`
	// Partial is true when some usage that day had no price, so the real
	// spend is at least SpentUSD.
	Partial bool `json:"partial,omitempty"`
}
