package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestGlobTool_PatternsGitignoreSortAndCap(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()

	mustWrite := func(rel string, age time.Duration) {
		t.Helper()
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte("x"), 0644); err != nil {
			t.Fatal(err)
		}
		ts := time.Now().Add(-age)
		if err := os.Chtimes(full, ts, ts); err != nil {
			t.Fatal(err)
		}
	}

	if err := os.WriteFile(filepath.Join(dir, ".gitignore"), []byte("build/\n*.tmp\n"), 0644); err != nil {
		t.Fatal(err)
	}
	mustWrite("main.go", 3*time.Minute)
	mustWrite("pkg/a.go", 1*time.Minute)
	mustWrite("pkg/sub/b.go", 2*time.Minute)
	mustWrite("pkg/sub/notes.md", 30*time.Second)
	mustWrite("build/out.go", 10*time.Second)
	mustWrite("scratch.tmp", 5*time.Second)

	globTool := NewGlobTool(dir)

	// Recursive **/*.go sorted by mtime (newest first)
	raw, _ := json.Marshal(map[string]any{"pattern": "**/*.go"})
	out, err := globTool.Execute(ctx, raw)
	if err != nil {
		t.Fatalf("glob failed: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	wantMtime := []string{"pkg/a.go", "pkg/sub/b.go", "main.go"}
	if strings.Join(lines, ",") != strings.Join(wantMtime, ",") {
		t.Fatalf("mtime order = %v, want %v", lines, wantMtime)
	}

	// Sort by path
	raw, _ = json.Marshal(map[string]any{"pattern": "**/*.go", "sort": "path"})
	out, err = globTool.Execute(ctx, raw)
	if err != nil {
		t.Fatalf("glob path sort failed: %v", err)
	}
	lines = strings.Split(strings.TrimSpace(out), "\n")
	wantPath := []string{"main.go", "pkg/a.go", "pkg/sub/b.go"}
	if strings.Join(lines, ",") != strings.Join(wantPath, ",") {
		t.Fatalf("path order = %v, want %v", lines, wantPath)
	}

	// Brace expansion + cap
	raw, _ = json.Marshal(map[string]any{"pattern": "**/*.{go,md}", "sort": "path", "max_results": 2})
	out, err = globTool.Execute(ctx, raw)
	if err != nil {
		t.Fatalf("glob cap failed: %v", err)
	}
	if !strings.Contains(out, "truncated at 2 results") {
		t.Errorf("expected truncation message, got:\n%s", out)
	}

	// Traversal denied
	raw, _ = json.Marshal(map[string]any{"pattern": "*", "path": ".."})
	if _, err := globTool.Execute(ctx, raw); err == nil {
		t.Fatal("expected traversal path to be rejected")
	}
}
