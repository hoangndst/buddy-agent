package memory

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestLoadInstructions_HierarchicalChain(t *testing.T) {
	ws := t.TempDir()
	sub := filepath.Join(ws, "pkg", "api")
	if err := os.MkdirAll(sub, 0755); err != nil {
		t.Fatal(err)
	}

	if err := os.WriteFile(filepath.Join(ws, "AGENTS.md"), []byte("root agents rule"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "CLAUDE.md"), []byte("root claude rule"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "pkg", "AGENTS.md"), []byte("pkg agents rule"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "CLAUDE.md"), []byte("api claude rule"), 0644); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(ws)
	files, err := mgr.LoadInstructions("pkg/api")
	if err != nil {
		t.Fatalf("LoadInstructions failed: %v", err)
	}
	if len(files) != 4 {
		t.Fatalf("expected 4 instruction files, got %d: %+v", len(files), files)
	}

	wantPaths := []string{"AGENTS.md", "CLAUDE.md", "pkg/AGENTS.md", "pkg/api/CLAUDE.md"}
	for i, want := range wantPaths {
		if files[i].Path != want {
			t.Errorf("files[%d].Path = %q, want %q", i, files[i].Path, want)
		}
	}

	// Verify activeDir integrates cleanly into LoadSystemPrompt
	prompt, err := mgr.WithActiveDir(sub).LoadSystemPrompt()
	if err != nil {
		t.Fatalf("LoadSystemPrompt failed: %v", err)
	}
	if !strings.Contains(prompt, "## Project Instructions") {
		t.Fatalf("expected Project Instructions section in system prompt")
	}
	idxRoot := strings.Index(prompt, "root agents rule")
	idxPkg := strings.Index(prompt, "pkg agents rule")
	idxAPI := strings.Index(prompt, "api claude rule")
	if idxRoot < 0 || idxPkg <= idxRoot || idxAPI <= idxPkg {
		t.Fatalf("expected root -> pkg -> api order, got indices %d, %d, %d", idxRoot, idxPkg, idxAPI)
	}
}

func TestLoadInstructions_BoundedSize(t *testing.T) {
	ws := t.TempDir()
	big := strings.Repeat("a", MaxInstructionFileBytes+500)
	if err := os.WriteFile(filepath.Join(ws, "AGENTS.md"), []byte(big), 0644); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(ws)
	files, err := mgr.LoadInstructions()
	if err != nil {
		t.Fatalf("LoadInstructions failed: %v", err)
	}
	if len(files) != 1 {
		t.Fatalf("expected 1 file, got %d", len(files))
	}
	if !files[0].Truncated {
		t.Fatalf("expected truncated=true")
	}
	if !strings.Contains(files[0].Content, "truncated") {
		t.Fatalf("expected truncation notice in content")
	}
}

func TestLoadInstructions_RejectsTraversalAndSymlinkEscape(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()
	secret := filepath.Join(outside, "AGENTS.md")
	if err := os.WriteFile(secret, []byte("SECRET"), 0644); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(ws)
	if _, err := mgr.LoadInstructions("../escape"); err == nil {
		t.Fatalf("expected traversal error for ../escape")
	}
	if _, err := mgr.LoadInstructions(outside); err == nil {
		t.Fatalf("expected error for active dir outside workspace")
	}

	// Symlink escape inside workspace should be blocked by os.OpenRoot.
	if err := os.Symlink(secret, filepath.Join(ws, "AGENTS.md")); err == nil {
		files, err := mgr.LoadInstructions()
		if err != nil {
			t.Fatalf("unexpected error: %v", err)
		}
		if len(files) != 0 {
			t.Fatalf("expected symlink escape to be ignored, got %+v", files)
		}
	}
}

func TestAppendMemory_OpenRootConfined(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()
	target := filepath.Join(outside, "outside.md")
	if err := os.WriteFile(target, []byte("untouched"), 0644); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(ws)
	if err := mgr.AppendMemory("fact one"); err != nil {
		t.Fatalf("AppendMemory failed: %v", err)
	}
	data, err := os.ReadFile(filepath.Join(ws, "MEMORY.md"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), "- fact one") {
		t.Fatalf("expected fact one in MEMORY.md, got %q", string(data))
	}

	// Replace MEMORY.md with symlink pointing outside workspace and ensure AppendMemory fails.
	if err := os.Remove(filepath.Join(ws, "MEMORY.md")); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(target, filepath.Join(ws, "MEMORY.md")); err == nil {
		if err := mgr.AppendMemory("should fail"); err == nil {
			t.Fatalf("expected AppendMemory to reject symlink escape via os.OpenRoot")
		}
		outsideData, _ := os.ReadFile(target)
		if string(outsideData) != "untouched" {
			t.Fatalf("outside file was modified: %q", string(outsideData))
		}
	}
}
