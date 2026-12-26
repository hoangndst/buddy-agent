package tui

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestInputHistorySkipsCorruptAndOversizedRecords(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.jsonl")
	valid := func(prompt string) string {
		return fmt.Sprintf(`{"prompt":%q,"timestamp":1}`+"\n", prompt)
	}
	content := valid("before") + "not-json\n" + `{"prompt":"` + strings.Repeat("x", inputHistoryEntryMaxBytes+1) + `"}` + "\n" + valid("after")
	if err := os.WriteFile(path, []byte(content), 0600); err != nil {
		t.Fatal(err)
	}

	history, err := NewInputHistoryRing(path)
	if err != nil {
		t.Fatalf("load history with malformed records: %v", err)
	}
	if len(history.entries) != 2 {
		t.Fatalf("loaded %d entries, want valid records around corrupt lines", len(history.entries))
	}
	if history.entries[0].Prompt != "before" || history.entries[1].Prompt != "after" {
		t.Fatalf("loaded prompts = %#v, want before and after", history.entries)
	}
}

func TestInputHistoryRingPersistenceNavigationAndLimit(t *testing.T) {
	path := filepath.Join(t.TempDir(), "nested", "history.jsonl")
	h, err := NewInputHistoryRing(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := h.Add("first"); err != nil {
		t.Fatal(err)
	}
	if err := h.Add("first"); err != nil {
		t.Fatal(err)
	}
	for i := 0; i < inputHistoryLimit; i++ {
		if err := h.Add(fmt.Sprintf("prompt-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	if len(h.entries) != inputHistoryLimit {
		t.Fatalf("history has %d entries, want %d", len(h.entries), inputHistoryLimit)
	}
	if got, ok := h.Previous("draft"); !ok || got != "prompt-499" {
		t.Fatalf("previous = %q, %v", got, ok)
	}
	if got, ok := h.Next(); !ok || got != "draft" {
		t.Fatalf("next should restore draft, got %q, %v", got, ok)
	}
	reloaded, err := NewInputHistoryRing(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.entries) != inputHistoryLimit {
		t.Fatalf("reloaded history has %d entries", len(reloaded.entries))
	}
	contents, err := os.ReadFile(path)
	if err != nil {
		t.Fatal(err)
	}
	if lines := strings.Count(string(contents), "\n"); lines != inputHistoryLimit {
		t.Fatalf("persisted %d history entries, want %d", lines, inputHistoryLimit)
	}
	if _, err := os.Stat(path); err != nil {
		t.Fatal(err)
	}
}

func TestInputHistoryRingConcurrentInstancesPreserveCompactedEntries(t *testing.T) {
	path := filepath.Join(t.TempDir(), "history.jsonl")
	a, err := NewInputHistoryRing(path)
	if err != nil {
		t.Fatal(err)
	}
	for i := 0; i < inputHistoryLimit; i++ {
		if err := a.Add(fmt.Sprintf("prompt-%d", i)); err != nil {
			t.Fatal(err)
		}
	}
	b, err := NewInputHistoryRing(path)
	if err != nil {
		t.Fatal(err)
	}
	if err := a.Add("from-a"); err != nil {
		t.Fatal(err)
	}
	if err := b.Add("from-b"); err != nil {
		t.Fatal(err)
	}
	reloaded, err := NewInputHistoryRing(path)
	if err != nil {
		t.Fatal(err)
	}
	if len(reloaded.entries) != inputHistoryLimit || reloaded.entries[len(reloaded.entries)-2].Prompt != "from-a" || reloaded.entries[len(reloaded.entries)-1].Prompt != "from-b" {
		t.Fatalf("compaction lost concurrent prompts: len=%d tail=%+v", len(reloaded.entries), reloaded.entries[max(0, len(reloaded.entries)-2):])
	}
}
