// Package cost provides model pricing tables, prompt-cache telemetry, and
// thread-safe per-session token/cost tracking.
package cost

import (
	"regexp"
	"sort"
	"strings"
	"time"
)

// ModelPricing defines per-million-token pricing in USD for a model.
type ModelPricing struct {
	InputPerMillion      float64
	OutputPerMillion     float64
	CacheReadPerMillion  float64
	CacheWritePerMillion float64
}

// TokenUsage records token counts and elapsed duration for a turn or cumulative session.
type TokenUsage struct {
	InputTokens      int64
	OutputTokens     int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	ReasoningTokens  int64
	Duration         time.Duration
}

// CostBreakdown contains itemized estimated USD costs and prompt-cache hit rate.
type CostBreakdown struct {
	InputUSD      float64
	OutputUSD     float64
	CacheReadUSD  float64
	CacheWriteUSD float64
	TotalUSD      float64
	CacheHitRate  float64
}

// builtinPricing maps normalized model prefixes to published USD per 1M token prices.
var builtinPricing = map[string]ModelPricing{
	// OpenAI
	"gpt-5": {
		InputPerMillion:     1.25,
		OutputPerMillion:    10.00,
		CacheReadPerMillion: 0.125,
	},
	"gpt-4o": {
		InputPerMillion:     2.50,
		OutputPerMillion:    10.00,
		CacheReadPerMillion: 1.25,
	},
	"gpt-4o-mini": {
		InputPerMillion:     0.15,
		OutputPerMillion:    0.60,
		CacheReadPerMillion: 0.075,
	},
	"o3": {
		InputPerMillion:     2.00,
		OutputPerMillion:    8.00,
		CacheReadPerMillion: 0.50,
	},
	"o4-mini": {
		InputPerMillion:     1.10,
		OutputPerMillion:    4.40,
		CacheReadPerMillion: 0.275,
	},

	// Anthropic
	"claude-opus-4": {
		InputPerMillion:      15.00,
		OutputPerMillion:     75.00,
		CacheReadPerMillion:  1.50,
		CacheWritePerMillion: 18.75,
	},
	"claude-sonnet-4": {
		InputPerMillion:      3.00,
		OutputPerMillion:     15.00,
		CacheReadPerMillion:  0.30,
		CacheWritePerMillion: 3.75,
	},
	"claude-3-7-sonnet": {
		InputPerMillion:      3.00,
		OutputPerMillion:     15.00,
		CacheReadPerMillion:  0.30,
		CacheWritePerMillion: 3.75,
	},
	"claude-3-5-sonnet": {
		InputPerMillion:      3.00,
		OutputPerMillion:     15.00,
		CacheReadPerMillion:  0.30,
		CacheWritePerMillion: 3.75,
	},
	"claude-3-5-haiku": {
		InputPerMillion:      0.80,
		OutputPerMillion:     4.00,
		CacheReadPerMillion:  0.08,
		CacheWritePerMillion: 1.00,
	},

	// Gemini
	"gemini-2.5-pro": {
		InputPerMillion:     1.25,
		OutputPerMillion:    10.00,
		CacheReadPerMillion: 0.3125,
	},
	"gemini-2.5-flash": {
		InputPerMillion:     0.30,
		OutputPerMillion:    2.50,
		CacheReadPerMillion: 0.075,
	},
	"gemini-3": {
		InputPerMillion:     2.00,
		OutputPerMillion:    12.00,
		CacheReadPerMillion: 0.20,
	},
}

var (
	sortedPricingPrefixes []string
	dateSuffixPattern     = regexp.MustCompile(`-(\d{4}-\d{2}-\d{2}|\d{8})$`)
)

func init() {
	sortedPricingPrefixes = make([]string, 0, len(builtinPricing))
	for prefix := range builtinPricing {
		sortedPricingPrefixes = append(sortedPricingPrefixes, prefix)
	}
	sort.Slice(sortedPricingPrefixes, func(i, j int) bool {
		if len(sortedPricingPrefixes[i]) != len(sortedPricingPrefixes[j]) {
			return len(sortedPricingPrefixes[i]) > len(sortedPricingPrefixes[j])
		}
		return sortedPricingPrefixes[i] < sortedPricingPrefixes[j]
	})
}

// normalizeModel lowercases a model identifier, removes any leading provider
// namespace (e.g. "openai/"), and strips trailing date or "-latest" suffixes.
func normalizeModel(model string) string {
	m := strings.ToLower(strings.TrimSpace(model))
	if m == "" {
		return ""
	}
	if idx := strings.LastIndex(m, "/"); idx >= 0 && idx+1 < len(m) {
		m = m[idx+1:]
	}
	m = strings.TrimSuffix(m, "-latest")
	m = dateSuffixPattern.ReplaceAllString(m, "")
	return m
}

// LookupPricing returns the built-in pricing for model using longest-prefix
// matching after normalization. For unknown or local models it returns (ModelPricing{}, false).
func LookupPricing(model string) (ModelPricing, bool) {
	norm := normalizeModel(model)
	if norm == "" {
		return ModelPricing{}, false
	}
	if p, ok := builtinPricing[norm]; ok {
		return p, true
	}
	for _, prefix := range sortedPricingPrefixes {
		if strings.HasPrefix(norm, prefix) {
			return builtinPricing[prefix], true
		}
	}
	return ModelPricing{}, false
}

// cacheHitRate computes cacheRead / (cacheRead + input) when the denominator is positive.
func cacheHitRate(u TokenUsage) float64 {
	if u.CacheReadTokens <= 0 {
		return 0
	}
	input := u.InputTokens
	if input < 0 {
		input = 0
	}
	denom := u.CacheReadTokens + input
	if denom <= 0 {
		return 0
	}
	return float64(u.CacheReadTokens) / float64(denom)
}

// EstimateCost estimates the USD cost breakdown for the given model and token usage.
// For unknown or local models, it returns zero USD costs with known=false while still
// populating CacheHitRate.
func EstimateCost(model string, u TokenUsage) (CostBreakdown, bool) {
	out := CostBreakdown{
		CacheHitRate: cacheHitRate(u),
	}
	pricing, ok := LookupPricing(model)
	if !ok {
		return out, false
	}
	const perMillion = 1_000_000.0
	if u.InputTokens > 0 {
		out.InputUSD = float64(u.InputTokens) * pricing.InputPerMillion / perMillion
	}
	if u.OutputTokens > 0 {
		out.OutputUSD = float64(u.OutputTokens) * pricing.OutputPerMillion / perMillion
	}
	if u.CacheReadTokens > 0 {
		out.CacheReadUSD = float64(u.CacheReadTokens) * pricing.CacheReadPerMillion / perMillion
	}
	if u.CacheWriteTokens > 0 {
		out.CacheWriteUSD = float64(u.CacheWriteTokens) * pricing.CacheWritePerMillion / perMillion
	}
	out.TotalUSD = out.InputUSD + out.OutputUSD + out.CacheReadUSD + out.CacheWriteUSD
	return out, true
}
