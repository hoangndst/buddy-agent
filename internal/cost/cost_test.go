package cost

import (
	"math"
	"strings"
	"sync"
	"testing"
	"time"
)

func almostEqual(a, b, tol float64) bool {
	return math.Abs(a-b) <= tol
}

func TestLookupPricingAllBuiltinModels(t *testing.T) {
	models := []string{
		"gpt-5",
		"gpt-4o",
		"gpt-4o-mini",
		"o3",
		"o4-mini",
		"claude-opus-4",
		"claude-sonnet-4",
		"claude-3-7-sonnet",
		"claude-3-5-sonnet",
		"claude-3-5-haiku",
		"gemini-2.5-pro",
		"gemini-2.5-flash",
		"gemini-3",
	}
	for _, m := range models {
		p, ok := LookupPricing(m)
		if !ok {
			t.Errorf("LookupPricing(%q): expected known=true", m)
			continue
		}
		if p.InputPerMillion <= 0 || p.OutputPerMillion <= 0 {
			t.Errorf("LookupPricing(%q): expected positive input/output pricing, got %+v", m, p)
		}
	}
}

func TestLookupPricingNormalizationAndLongestPrefix(t *testing.T) {
	cases := []struct {
		name     string
		model    string
		wantOK   bool
		wantIn   float64
		wantOut  float64
	}{
		{"exact gpt-4o-mini with date", "gpt-4o-mini-2024-07-18", true, 0.15, 0.60},
		{"provider prefix and compact date", "anthropic/claude-sonnet-4-20250514", true, 3.00, 15.00},
		{"uppercase with latest suffix", "OPENAI/GPT-5-latest", true, 1.25, 10.00},
		{"gemini preview prefix match", "gemini-2.5-flash-preview-05-20", true, 0.30, 2.50},
		{"claude opus 4 dated", "claude-opus-4-20250514", true, 15.00, 75.00},
		{"gpt-4o dated", "gpt-4o-2024-11-20", true, 2.50, 10.00},
		{"o4-mini dated", "o4-mini-2025-04-16", true, 1.10, 4.40},
		{"unknown local model", "llama3.2:latest", false, 0, 0},
		{"unknown ollama tag", "qwen2.5-coder:7b", false, 0, 0},
		{"empty model", "   ", false, 0, 0},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			p, ok := LookupPricing(tc.model)
			if ok != tc.wantOK {
				t.Fatalf("LookupPricing(%q) ok=%v, want %v", tc.model, ok, tc.wantOK)
			}
			if !ok {
				return
			}
			if !almostEqual(p.InputPerMillion, tc.wantIn, 1e-9) || !almostEqual(p.OutputPerMillion, tc.wantOut, 1e-9) {
				t.Fatalf("LookupPricing(%q) = %+v, want input=%v output=%v", tc.model, p, tc.wantIn, tc.wantOut)
			}
		})
	}
}

func TestEstimateCostBreakdown(t *testing.T) {
	u := TokenUsage{
		InputTokens:      1_000_000,
		OutputTokens:     500_000,
		CacheReadTokens:  3_000_000,
		CacheWriteTokens: 200_000,
		ReasoningTokens:  100_000,
	}
	bd, ok := EstimateCost("claude-sonnet-4-20250514", u)
	if !ok {
		t.Fatal("expected known=true for claude-sonnet-4-20250514")
	}
	if !almostEqual(bd.InputUSD, 3.00, 1e-9) {
		t.Errorf("InputUSD = %v, want 3.00", bd.InputUSD)
	}
	if !almostEqual(bd.OutputUSD, 7.50, 1e-9) {
		t.Errorf("OutputUSD = %v, want 7.50", bd.OutputUSD)
	}
	if !almostEqual(bd.CacheReadUSD, 0.90, 1e-9) {
		t.Errorf("CacheReadUSD = %v, want 0.90", bd.CacheReadUSD)
	}
	if !almostEqual(bd.CacheWriteUSD, 0.75, 1e-9) {
		t.Errorf("CacheWriteUSD = %v, want 0.75", bd.CacheWriteUSD)
	}
	if !almostEqual(bd.TotalUSD, 12.15, 1e-9) {
		t.Errorf("TotalUSD = %v, want 12.15", bd.TotalUSD)
	}
	if !almostEqual(bd.CacheHitRate, 0.75, 1e-9) {
		t.Errorf("CacheHitRate = %v, want 0.75", bd.CacheHitRate)
	}
}

func TestEstimateCostUnknownModelKeepsCacheHitRate(t *testing.T) {
	u := TokenUsage{
		InputTokens:     200,
		OutputTokens:    100,
		CacheReadTokens: 800,
	}
	bd, ok := EstimateCost("local/llama3", u)
	if ok {
		t.Fatal("expected known=false for unknown model")
	}
	if bd.TotalUSD != 0 || bd.InputUSD != 0 || bd.OutputUSD != 0 || bd.CacheReadUSD != 0 || bd.CacheWriteUSD != 0 {
		t.Fatalf("expected zero USD breakdown, got %+v", bd)
	}
	if !almostEqual(bd.CacheHitRate, 0.8, 1e-9) {
		t.Errorf("CacheHitRate = %v, want 0.8", bd.CacheHitRate)
	}
}

func TestSessionTrackerLifecycleAndSummary(t *testing.T) {
	tr := NewSessionTracker()
	if tr.Turns() != 0 || tr.CacheHitRate() != 0 || tr.TokensPerSecond() != 0 {
		t.Fatalf("expected zero initial tracker state")
	}

	tr.Record(TokenUsage{
		InputTokens:      1000,
		OutputTokens:     250,
		CacheReadTokens:  3000,
		CacheWriteTokens: 500,
		ReasoningTokens:  50,
		Duration:         2 * time.Second,
	})
	tr.Record(TokenUsage{
		InputTokens:      -10, // ignored
		OutputTokens:     250,
		CacheReadTokens:  1000,
		Duration:         3 * time.Second,
	})

	if tr.Turns() != 2 {
		t.Fatalf("Turns = %d, want 2", tr.Turns())
	}
	tot := tr.Totals()
	if tot.InputTokens != 1000 || tot.OutputTokens != 500 || tot.CacheReadTokens != 4000 || tot.CacheWriteTokens != 500 || tot.ReasoningTokens != 50 {
		t.Fatalf("unexpected totals: %+v", tot)
	}
	if !almostEqual(tr.CacheHitRate(), 0.8, 1e-9) {
		t.Errorf("CacheHitRate = %v, want 0.8", tr.CacheHitRate())
	}
	if !almostEqual(tr.TokensPerSecond(), 100.0, 1e-9) {
		t.Errorf("TokensPerSecond = %v, want 100.0", tr.TokensPerSecond())
	}

	costUSD, ok := tr.EstimatedCostUSD("gpt-4o")
	if !ok || costUSD <= 0 {
		t.Fatalf("EstimatedCostUSD(gpt-4o) = (%v, %v), want > 0, true", costUSD, ok)
	}

	summary := tr.FormatSummary("gpt-4o")
	for _, want := range []string{"gpt-4o", "Turns:", "1,000", "500", "80.0% hit rate", "100.0 tok/s", "$"} {
		if !strings.Contains(summary, want) {
			t.Errorf("FormatSummary missing %q:\n%s", want, summary)
		}
	}

	unknownSummary := tr.FormatSummary("local-model")
	if !strings.Contains(unknownSummary, "n/a (unknown model)") {
		t.Errorf("expected unknown model cost marker in summary:\n%s", unknownSummary)
	}

	tr.Reset()
	if tr.Turns() != 0 || tr.Totals().InputTokens != 0 {
		t.Fatalf("expected tracker reset to zero, got turns=%d totals=%+v", tr.Turns(), tr.Totals())
	}
}

func TestSessionTrackerConcurrency(t *testing.T) {
	tr := NewSessionTracker()
	const workers = 16
	const iters = 200

	var wg sync.WaitGroup
	wg.Add(workers)
	for i := 0; i < workers; i++ {
		go func() {
			defer wg.Done()
			for j := 0; j < iters; j++ {
				tr.Record(TokenUsage{
					InputTokens:     10,
					OutputTokens:    5,
					CacheReadTokens: 15,
					Duration:        10 * time.Millisecond,
				})
				_ = tr.CacheHitRate()
				_ = tr.TokensPerSecond()
				_, _ = tr.EstimatedCostUSD("gpt-4o")
				_ = tr.FormatSummary("gpt-4o")
			}
		}()
	}
	wg.Wait()

	wantTurns := workers * iters
	if tr.Turns() != wantTurns {
		t.Fatalf("Turns = %d, want %d", tr.Turns(), wantTurns)
	}
	tot := tr.Totals()
	if tot.InputTokens != int64(wantTurns*10) || tot.OutputTokens != int64(wantTurns*5) || tot.CacheReadTokens != int64(wantTurns*15) {
		t.Fatalf("unexpected totals after concurrent updates: %+v", tot)
	}
}
