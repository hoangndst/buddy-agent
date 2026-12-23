package agent

import (
	"testing"

	"github.com/hoangndst/buddy-agent/internal/agent/provider"
	"github.com/hoangndst/buddy-agent/internal/history"
)

func TestStallGuardRepeatedOneStep(t *testing.T) {
	var g stallGuard
	call := provider.ToolCall{ID: "id", Name: "read_file", Arguments: `{"path":"x"}`}
	result := history.ToolResult{ToolCallID: "id", Name: "read_file", Content: "same"}
	if g.observe([]provider.ToolCall{call}, []history.ToolResult{result}) {
		t.Fatal("first action reported as a stall")
	}
	call.ID, result.ToolCallID = "new-id", "new-id"
	for i := 0; i < 2; i++ {
		if g.observe([]provider.ToolCall{call}, []history.ToolResult{result}) {
			t.Fatalf("stall reported after only %d identical batches", i+2)
		}
	}
	if !g.observe([]provider.ToolCall{call}, []history.ToolResult{result}) {
		t.Fatal("four identical action/result batches were not detected")
	}
}

func TestStallGuardDetectsThreeBatchCycle(t *testing.T) {
	var g stallGuard
	observe := func(value string) bool {
		return g.observe([]provider.ToolCall{{ID: "id", Name: "x", Arguments: value}}, []history.ToolResult{{ToolCallID: "id", Name: "x", Content: value}})
	}
	sequence := []string{"a", "b", "c", "a", "b", "c", "a", "b", "c", "a", "b", "c"}
	for i, value := range sequence {
		got := observe(value)
		if got != (i == len(sequence)-1) {
			t.Fatalf("batch %d stall=%v", i+1, got)
		}
	}
}

func TestStallGuardRepeatedBatch(t *testing.T) {
	var g stallGuard
	calls := []provider.ToolCall{{ID: "one", Name: "read_file", Arguments: "a"}, {ID: "two", Name: "write_file", Arguments: "b"}}
	results := []history.ToolResult{{ToolCallID: "one", Name: "read_file", Content: "A"}, {ToolCallID: "two", Name: "write_file", Content: "B"}}
	for i := 0; i < 4; i++ {
		if got := g.observe(calls, results); got != (i == 3) {
			t.Fatalf("batch %d stall=%v, want %v", i+1, got, i == 3)
		}
	}
}

func TestStallGuardRequiresIdenticalActionAndResult(t *testing.T) {
	var g stallGuard
	observe := func(arg, output string) bool {
		return g.observe([]provider.ToolCall{{ID: "id", Name: "read_file", Arguments: arg}}, []history.ToolResult{{ToolCallID: "id", Name: "read_file", Content: output}})
	}
	if observe("a", "A") || observe("b", "A") || observe("b", "B") || observe("b", "B") {
		t.Fatal("different actions or outcomes were reported as a repeated cycle")
	}
}

func TestStallGuardDoesNotCountCallsWithinBatchAsCycles(t *testing.T) {
	var g stallGuard
	calls := []provider.ToolCall{{ID: "a", Name: "x", Arguments: "same"}, {ID: "b", Name: "x", Arguments: "same"}}
	results := []history.ToolResult{{ToolCallID: "a", Name: "x", Content: "same"}, {ToolCallID: "b", Name: "x", Content: "same"}}
	if g.observe(calls, results) {
		t.Fatal("repeated calls within one batch counted as repeated batches")
	}
}

func TestStallGuardRejectsMismatchedResults(t *testing.T) {
	var g stallGuard
	if g.observe([]provider.ToolCall{{ID: "call", Name: "x"}}, []history.ToolResult{{ToolCallID: "other", Name: "x"}}) {
		t.Fatal("mismatched result ID reported as a stall")
	}
}

func TestStallGuardIgnoresBashTimingOnly(t *testing.T) {
	var g stallGuard
	for i, duration := range []string{"1ms", "2ms", "3ms", "4ms", "5ms"} {
		output := "Duration: one"
		if i > 0 {
			output = "Duration: two"
		}
		result := history.ToolResult{Name: "bash", ToolCallID: "id", Content: "Exit Code: 0\nDuration: " + duration + "\nStdout:\n" + output + "\nStderr:\n(empty)"}
		if g.observe([]provider.ToolCall{{ID: "id", Name: "bash", Arguments: "{}"}}, []history.ToolResult{result}) != (i == 4) {
			t.Fatalf("wrong detection at index %d", i)
		}
	}
}
