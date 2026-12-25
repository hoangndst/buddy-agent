package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strings"
	"testing"
)

func TestEditFile_UniqueMatchAndReplaceAll(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()
	writeTool := NewWriteFileTool(dir)
	editTool := NewEditFileTool(dir)

	writeArgs, _ := json.Marshal(map[string]string{
		"path":    "dup.txt",
		"content": "alpha\nfoo\nbeta\nfoo\ngamma\nfoo\n",
	})
	if _, err := writeTool.Execute(ctx, writeArgs); err != nil {
		t.Fatal(err)
	}

	// Default (replace_all=false) must fail when target appears >1 times.
	dupArgs, _ := json.Marshal(map[string]any{
		"path":        "dup.txt",
		"target":      "foo",
		"replacement": "bar",
	})
	_, err := editTool.Execute(ctx, dupArgs)
	if err == nil {
		t.Fatal("expected error for non-unique target")
	}
	if !strings.Contains(err.Error(), "3 times") {
		t.Fatalf("expected error to include match count '3 times', got: %v", err)
	}
	if !strings.Contains(err.Error(), "replace_all") {
		t.Fatalf("expected error to mention replace_all, got: %v", err)
	}

	// File must be untouched after failed edit.
	data, _ := os.ReadFile(filepath.Join(dir, "dup.txt"))
	if strings.Contains(string(data), "bar") {
		t.Fatalf("file was modified on rejected non-unique edit: %s", string(data))
	}

	// replace_all=true should replace all 3 occurrences.
	allArgs, _ := json.Marshal(map[string]any{
		"path":        "dup.txt",
		"target":      "foo",
		"replacement": "bar",
		"replace_all": true,
	})
	out, err := editTool.Execute(ctx, allArgs)
	if err != nil {
		t.Fatalf("replace_all failed: %v", err)
	}
	if !strings.Contains(out, "3 occurrences") {
		t.Errorf("expected count in success output, got: %s", out)
	}
	data, _ = os.ReadFile(filepath.Join(dir, "dup.txt"))
	if string(data) != "alpha\nbar\nbeta\nbar\ngamma\nbar\n" {
		t.Fatalf("unexpected content after replace_all: %q", string(data))
	}
}

func TestSearchFiles_RegexGlobAndGitignore(t *testing.T) {
	dir := t.TempDir()
	ctx := context.Background()

	mustWrite := func(rel, content string) {
		t.Helper()
		full := filepath.Join(dir, filepath.FromSlash(rel))
		if err := os.MkdirAll(filepath.Dir(full), 0755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(content), 0644); err != nil {
			t.Fatal(err)
		}
	}

	mustWrite(".gitignore", "ignored_dir/\n*.log\n!keep.log\n")
	mustWrite("src/app.go", "package src\nfunc HandleUser123() {}\n")
	mustWrite("src/app.ts", "export function HandleUser456() {}\n")
	mustWrite("ignored_dir/secret.go", "func HandleUser999() {}\n")
	mustWrite("debug.log", "HandleUser000\n")
	mustWrite("keep.log", "HandleUser777\n")

	searchTool := NewSearchFilesTool(dir)
	root, err := os.OpenRoot(dir)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { _ = root.Close() }()

	// Test pure-Go regex + gitignore directly (independent of whether rg is installed).
	reOut, err := searchTool.searchPureGo(ctx, root, ".", searchFilesInput{
		Query: `HandleUser\d+`,
		Path:  ".",
		Regex: true,
	}, regexp.MustCompile(`HandleUser\d+`), 50)
	if err != nil {
		t.Fatalf("searchPureGo regex failed: %v", err)
	}
	for _, want := range []string{"src/app.go:2:", "src/app.ts:1:", "keep.log:1:"} {
		if !strings.Contains(reOut, filepath.FromSlash(want)) {
			t.Errorf("expected match %q in:\n%s", want, reOut)
		}
	}
	for _, unwanted := range []string{"ignored_dir", "debug.log"} {
		if strings.Contains(reOut, unwanted) {
			t.Errorf("expected %q to be gitignored, got:\n%s", unwanted, reOut)
		}
	}

	// Test glob filter via Execute.
	globArgs, _ := json.Marshal(map[string]any{
		"query": `HandleUser\d+`,
		"regex": true,
		"glob":  "*.go",
	})
	globOut, err := searchTool.Execute(ctx, globArgs)
	if err != nil {
		t.Fatalf("Execute regex+glob failed: %v", err)
	}
	if !strings.Contains(globOut, "app.go") {
		t.Errorf("expected app.go match, got:\n%s", globOut)
	}
	if strings.Contains(globOut, "app.ts") || strings.Contains(globOut, "keep.log") {
		t.Errorf("expected glob '*.go' to exclude non-.go files, got:\n%s", globOut)
	}

	// Invalid regex returns clear error.
	badArgs, _ := json.Marshal(map[string]any{
		"query": "[unclosed",
		"regex": true,
	})
	if _, err := searchTool.Execute(ctx, badArgs); err == nil {
		t.Fatal("expected error for invalid regex")
	}
}

func TestRipgrepHelpers(t *testing.T) {
	args := buildRipgrepArgs(searchFilesInput{
		Query: "foo",
		Glob:  "*.go",
		Regex: false,
	})
	want := []string{"--no-config", "--line-number", "--no-heading", "--color=never", "--with-filename", "--max-filesize=2M", "--fixed-strings", "--glob=*.go", "--", "foo", "."}
	if !reflect.DeepEqual(args, want) {
		t.Fatalf("buildRipgrepArgs = %v, want %v", args, want)
	}

	// Leading-dash glob must stay bound to --glob= so it cannot be parsed as a separate flag.
	dashArgs := buildRipgrepArgs(searchFilesInput{
		Query: "foo",
		Glob:  "-exclude.go",
		Regex: true,
	})
	found := false
	for _, a := range dashArgs {
		if a == "--glob=-exclude.go" {
			found = true
		}
		if a == "-exclude.go" {
			t.Fatalf("dash-prefixed glob leaked as standalone flag: %v", dashArgs)
		}
	}
	if !found {
		t.Fatalf("expected --glob=-exclude.go in %v", dashArgs)
	}

	line, ok := formatRipgrepLine("./pkg/a.go:42:  return foo()\n", "sub", "foo", false)
	if !ok {
		t.Fatal("expected formatRipgrepLine to succeed")
	}
	wantLine := filepath.FromSlash("sub/pkg/a.go") + ":42: return foo()"
	if line != wantLine {
		t.Fatalf("formatRipgrepLine = %q, want %q", line, wantLine)
	}

	// Escape attempts must be rejected.
	if _, ok := formatRipgrepLine("../outside.go:1:secret\n", ".", "secret", false); ok {
		t.Fatal("expected escaping path to be rejected")
	}
}

func TestSearchWithRipgrep_TruncatesLargeOutputWithoutDeadlock(t *testing.T) {
	dir := t.TempDir()
	binDir := t.TempDir()
	// Fake `rg` emitting >128KB of matches (> standard 64KB OS pipe buffer).
	fakeRG := filepath.Join(binDir, "rg")
	script := "#!/bin/sh\ni=1\nwhile [ $i -le 3000 ]; do\n  printf './big.txt:%d:match-line-%04d-xxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxxx\\n' \"$i\" \"$i\"\n  i=$((i + 1))\ndone\n"
	if err := os.WriteFile(fakeRG, []byte(script), 0755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))

	searchTool := NewSearchFilesTool(dir)
	out, ok, err := searchTool.searchWithRipgrep(context.Background(), ".", searchFilesInput{
		Query: "match-line",
		Path:  ".",
	}, 5)
	if err != nil {
		t.Fatalf("searchWithRipgrep failed: %v", err)
	}
	if !ok {
		t.Fatal("expected fake rg to be used")
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 5 {
		t.Fatalf("expected 5 truncated lines, got %d:\n%s", len(lines), out)
	}
}
