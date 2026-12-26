package tools

import (
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNativeToolsStayWithinRoot(t *testing.T) {
	dir, other := t.TempDir(), t.TempDir()
	outside := filepath.Join(other, "private")
	if err := os.WriteFile(outside, []byte("outside-only"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(other, filepath.Join(dir, "link")); err != nil {
		t.Skip(err)
	}
	if err := os.Symlink(outside, filepath.Join(dir, "file")); err != nil {
		t.Fatal(err)
	}
	for _, tool := range []Tool{NewReadFileTool(dir), NewWriteFileTool(dir), NewEditFileTool(dir), NewListDirectoryTool(dir), NewSearchFilesTool(dir)} {
		for _, path := range []string{"link/private", "file", "link", outside} {
			raw, _ := json.Marshal(map[string]string{"path": path, "content": "changed", "target": "outside", "replacement": "changed", "query": "only"})
			text, err := tool.Execute(t.Context(), raw)
			if strings.Contains(text, "outside-only") || err == nil && tool.Name() != "search_files" {
				t.Errorf("%s path %s: %q (%v)", tool.Name(), path, text, err)
			}
		}
	}
	got, err := os.ReadFile(outside)
	if err != nil || string(got) != "outside-only" {
		t.Fatal("outside data changed")
	}
}

func TestRootedWriteReplacesHardLink(t *testing.T) {
	dir := t.TempDir()
	other := filepath.Join(t.TempDir(), "outside")
	if err := os.WriteFile(other, []byte("old"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Link(other, filepath.Join(dir, "linked")); err != nil {
		t.Skip(err)
	}
	if _, err := NewWriteFileTool(dir).Execute(t.Context(), json.RawMessage(`{"path":"linked","content":"new"}`)); err != nil {
		t.Fatal(err)
	}
	if b, err := os.ReadFile(other); err != nil || string(b) != "old" {
		t.Fatal("hard link modified outside data")
	}
}
