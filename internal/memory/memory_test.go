package memory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestMemoryManager(t *testing.T) {
	tempDir := t.TempDir()
	mgr := NewManager(tempDir)

	// Test 1: Fallback when SOUL.md does not exist
	prompt, err := mgr.LoadSystemPrompt()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(prompt, "Buddy") || !strings.Contains(prompt, "Curious before confident") {
		t.Errorf("expected prompt to contain Buddy's default identity, got: %s", prompt)
	}

	// Test 2: Create SOUL.md, USER.md, MEMORY.md
	if err := os.WriteFile(filepath.Join(tempDir, "SOUL.md"), []byte("Core Persona Text"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(tempDir, "USER.md"), []byte("User Profile Info"), 0644); err != nil {
		t.Fatal(err)
	}

	if err := mgr.AppendMemory("Key architecture note"); err != nil {
		t.Fatalf("failed to append memory: %v", err)
	}

	// Test 3: Save and load skill
	if err := mgr.SaveSkill("git-workflow", "Always use conventional commits."); err != nil {
		t.Fatalf("failed to save skill: %v", err)
	}

	prompt, err = mgr.LoadSystemPrompt()
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}

	if !strings.Contains(prompt, "Core Persona Text") {
		t.Errorf("missing SOUL content in prompt")
	}
	if !strings.Contains(prompt, "User Profile Info") {
		t.Errorf("missing USER content in prompt")
	}
	if !strings.Contains(prompt, "Key architecture note") {
		t.Errorf("missing MEMORY content in prompt")
	}
	if !strings.Contains(prompt, "git-workflow") {
		t.Errorf("missing skill in prompt")
	}
}

func TestSaveSkillPathConfinement(t *testing.T) {
	tempDir := t.TempDir()
	mgr := NewManager(tempDir)

	traversalNames := []string{
		"../outside",
		"../../outside",
		"nested/skill",
		`nested\skill`,
		"../../../etc/passwd",
	}

	for _, name := range traversalNames {
		err := mgr.SaveSkill(name, "malicious instructions")
		if err == nil {
			t.Errorf("expected SaveSkill to fail for traversal name %q", name)
		}
	}
}

func TestPromptCannotReadOutsideWorkspaceThroughLinks(t *testing.T) {
	dir, other := t.TempDir(), t.TempDir()
	if err := os.WriteFile(filepath.Join(other, "note.md"), []byte("outside-only"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(dir, "skills")); err != nil {
		t.Skip(err)
	}
	if err := os.Symlink(filepath.Join(other, "note.md"), filepath.Join(dir, "USER.md")); err != nil {
		t.Fatal(err)
	}
	prompt, err := NewManager(dir).LoadSystemPrompt()
	if err != nil || strings.Contains(prompt, "outside-only") {
		t.Fatalf("workspace prompt confinement failed: %v", err)
	}
}

func TestConsolidateMemoryDeduplicatesAndCapsSize(t *testing.T) {
	dir := t.TempDir()
	mgr := NewManager(dir)

	// Deduplication preserves non-bullet lines and keeps most recent occurrence
	initial := strings.Join([]string{
		"# Project Facts",
		"- fact A",
		"- fact B",
		"- fact A",
		"- fact C",
		"",
	}, "\n")
	memPath := filepath.Join(dir, "MEMORY.md")
	if err := os.WriteFile(memPath, []byte(initial), 0644); err != nil {
		t.Fatal(err)
	}
	if err := mgr.ConsolidateMemory(); err != nil {
		t.Fatalf("ConsolidateMemory failed: %v", err)
	}
	raw, err := os.ReadFile(memPath)
	if err != nil {
		t.Fatal(err)
	}
	got := string(raw)
	if strings.Count(got, "- fact A") != 1 {
		t.Fatalf("expected deduplicated fact A, got:\n%s", got)
	}
	if strings.Index(got, "- fact B") > strings.Index(got, "- fact A") {
		t.Fatalf("expected most recent fact A after fact B, got:\n%s", got)
	}

	// Auto-consolidation when AppendMemory crosses MaxMemoryBytes
	bigNote := strings.Repeat("x", 1024)
	for i := 0; i < 20; i++ {
		if err := mgr.AppendMemory(strings.Repeat("a", 8) + string(rune('A'+i)) + " " + bigNote); err != nil {
			t.Fatalf("AppendMemory %d failed: %v", i, err)
		}
	}
	after, err := os.ReadFile(memPath)
	if err != nil {
		t.Fatal(err)
	}
	if len(after) > MaxMemoryBytes {
		t.Fatalf("expected MEMORY.md <= %d bytes after auto-consolidation, got %d", MaxMemoryBytes, len(after))
	}
	if !strings.Contains(string(after), "aaaaaaaaT ") {
		t.Fatal("expected newest entry to be retained after trimming oldest entries")
	}

	// Verify no leftover temp files
	entries, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.Contains(e.Name(), ".tmp.") {
			t.Fatalf("found leftover temp file: %s", e.Name())
		}
	}
}
