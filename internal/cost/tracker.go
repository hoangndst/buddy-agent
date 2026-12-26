package cost

import (
	"fmt"
	"strconv"
	"strings"
	"sync"
)

// SessionTracker safely accumulates per-turn token usage, prompt-cache stats,
// and generation duration for a single session.
type SessionTracker struct {
	mu    sync.RWMutex
	turns int
	total TokenUsage
}

// NewSessionTracker creates an empty SessionTracker.
func NewSessionTracker() *SessionTracker {
	return &SessionTracker{}
}

// Record adds a single turn's token usage and duration to the cumulative totals.
// Negative fields are ignored.
func (t *SessionTracker) Record(u TokenUsage) {
	t.mu.Lock()
	defer t.mu.Unlock()

	t.turns++
	if u.InputTokens > 0 {
		t.total.InputTokens += u.InputTokens
	}
	if u.OutputTokens > 0 {
		t.total.OutputTokens += u.OutputTokens
	}
	if u.CacheReadTokens > 0 {
		t.total.CacheReadTokens += u.CacheReadTokens
	}
	if u.CacheWriteTokens > 0 {
		t.total.CacheWriteTokens += u.CacheWriteTokens
	}
	if u.ReasoningTokens > 0 {
		t.total.ReasoningTokens += u.ReasoningTokens
	}
	if u.Duration > 0 {
		t.total.Duration += u.Duration
	}
}

// Turns returns the number of recorded turns.
func (t *SessionTracker) Turns() int {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.turns
}

// Totals returns a snapshot of the cumulative TokenUsage.
func (t *SessionTracker) Totals() TokenUsage {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return t.total
}

// CacheHitRate returns cumulative cacheRead / (cacheRead + input), or 0 if unavailable.
func (t *SessionTracker) CacheHitRate() float64 {
	t.mu.RLock()
	defer t.mu.RUnlock()
	return cacheHitRate(t.total)
}

// TokensPerSecond returns cumulative output tokens per second of generation time,
// or 0 if no positive duration has been recorded.
func (t *SessionTracker) TokensPerSecond() float64 {
	t.mu.RLock()
	defer t.mu.RUnlock()
	if t.total.Duration <= 0 || t.total.OutputTokens <= 0 {
		return 0
	}
	return float64(t.total.OutputTokens) / t.total.Duration.Seconds()
}

// CostBreakdown computes the cumulative cost breakdown for model.
func (t *SessionTracker) CostBreakdown(model string) (CostBreakdown, bool) {
	t.mu.RLock()
	total := t.total
	t.mu.RUnlock()
	return EstimateCost(model, total)
}

// EstimatedCostUSD returns the cumulative estimated total USD cost for model,
// and whether the model matched the built-in pricing table.
func (t *SessionTracker) EstimatedCostUSD(model string) (float64, bool) {
	bd, ok := t.CostBreakdown(model)
	return bd.TotalUSD, ok
}

// Reset clears all accumulated turns and usage metrics.
func (t *SessionTracker) Reset() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.turns = 0
	t.total = TokenUsage{}
}

// FormatSummary returns a clean multi-line usage summary suitable for /usage output.
func (t *SessionTracker) FormatSummary(model string) string {
	t.mu.RLock()
	turns := t.turns
	total := t.total
	t.mu.RUnlock()

	displayModel := strings.TrimSpace(model)
	if displayModel == "" {
		displayModel = "unknown"
	}

	bd, known := EstimateCost(model, total)

	var b strings.Builder
	fmt.Fprintf(&b, "Session Usage (%s)\n", displayModel)
	fmt.Fprintf(&b, "  Turns:      %d\n", turns)
	fmt.Fprintf(&b, "  Input:      %s tokens\n", formatInt(total.InputTokens))
	fmt.Fprintf(&b, "  Output:     %s tokens\n", formatInt(total.OutputTokens))
	if total.ReasoningTokens > 0 {
		fmt.Fprintf(&b, "  Reasoning:  %s tokens\n", formatInt(total.ReasoningTokens))
	}
	if total.CacheReadTokens > 0 || total.CacheWriteTokens > 0 {
		fmt.Fprintf(&b, "  Cache read: %s tokens (%.1f%% hit rate)\n", formatInt(total.CacheReadTokens), bd.CacheHitRate*100)
		if total.CacheWriteTokens > 0 {
			fmt.Fprintf(&b, "  Cache write: %s tokens\n", formatInt(total.CacheWriteTokens))
		}
	}
	if total.Duration > 0 {
		tps := 0.0
		if total.OutputTokens > 0 {
			tps = float64(total.OutputTokens) / total.Duration.Seconds()
		}
		fmt.Fprintf(&b, "  Throughput: %.1f tok/s (%.2fs)\n", tps, total.Duration.Seconds())
	}
	if known {
		fmt.Fprintf(&b, "  Est. cost:  $%.4f", bd.TotalUSD)
	} else {
		fmt.Fprintf(&b, "  Est. cost:  n/a (unknown model)")
	}
	return b.String()
}

func formatInt(n int64) string {
	neg := n < 0
	s := strconv.FormatInt(n, 10)
	if neg {
		s = s[1:]
	}
	if len(s) <= 3 {
		if neg {
			return "-" + s
		}
		return s
	}
	var b strings.Builder
	if neg {
		b.WriteByte('-')
	}
	rem := len(s) % 3
	if rem > 0 {
		b.WriteString(s[:rem])
		if len(s) > rem {
			b.WriteByte(',')
		}
	}
	for i := rem; i < len(s); i += 3 {
		if i > rem {
			b.WriteByte(',')
		}
		b.WriteString(s[i : i+3])
	}
	return b.String()
}
