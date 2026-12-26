package tools

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestNotebookEditTool(t *testing.T) {
	ws := t.TempDir()
	nbPath := filepath.Join(ws, "demo.ipynb")
	initial := `{
 "nbformat": 4,
 "nbformat_minor": 5,
 "metadata": {
  "kernelspec": {"name": "python3", "display_name": "Python 3"}
 },
 "cells": [
  {
   "id": "cell-1",
   "cell_type": "code",
   "execution_count": 3,
   "metadata": {"tags": ["init"]},
   "outputs": [{"output_type": "stream", "name": "stdout", "text": ["hi\n"]}],
   "source": ["print('hi')\n"]
  },
  {
   "id": "cell-2",
   "cell_type": "markdown",
   "metadata": {},
   "source": ["# Title\n"]
  }
 ]
}`
	if err := os.WriteFile(nbPath, []byte(initial), 0644); err != nil {
		t.Fatal(err)
	}

	tool := NewNotebookEditTool(ws)
	if tool.ReadOnly() || !tool.WorkspaceConfined() {
		t.Fatal("notebook_edit must be non-read-only and workspace-confined")
	}

	// 1. Replace by cell_id preserves metadata, execution_count, outputs, and id
	res, err := tool.Execute(context.Background(), json.RawMessage(`{
		"path": "demo.ipynb",
		"edit_mode": "replace",
		"cell_id": "cell-1",
		"new_source": "x = 1\nprint(x)\n"
	}`))
	if err != nil {
		t.Fatalf("replace failed: %v", err)
	}
	if !strings.Contains(res, "Replaced cell 0") {
		t.Fatalf("unexpected replace result: %q", res)
	}

	// 2. Insert after cell_id
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{
		"path": "demo.ipynb",
		"edit_mode": "insert",
		"cell_id": "cell-1",
		"cell_type": "code",
		"new_source": "y = 2"
	}`)); err != nil {
		t.Fatalf("insert failed: %v", err)
	}

	// 3. Delete by cell_index (cell-2 moved to index 2)
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{
		"path": "demo.ipynb",
		"edit_mode": "delete",
		"cell_index": 2
	}`)); err != nil {
		t.Fatalf("delete failed: %v", err)
	}

	updatedBytes, err := os.ReadFile(nbPath)
	if err != nil {
		t.Fatal(err)
	}
	var nb map[string]any
	if err := json.Unmarshal(updatedBytes, &nb); err != nil {
		t.Fatalf("invalid updated notebook JSON: %v", err)
	}
	if nb["nbformat"].(float64) != 4 || nb["nbformat_minor"].(float64) != 5 {
		t.Fatalf("top-level metadata lost: %v", nb)
	}
	cells := nb["cells"].([]any)
	if len(cells) != 2 {
		t.Fatalf("expected 2 cells after insert+delete, got %d", len(cells))
	}
	c0 := cells[0].(map[string]any)
	if c0["id"] != "cell-1" || c0["execution_count"].(float64) != 3 {
		t.Fatalf("cell-1 metadata/execution_count not preserved: %v", c0)
	}
	if len(c0["outputs"].([]any)) != 1 {
		t.Fatalf("cell-1 outputs not preserved: %v", c0["outputs"])
	}
	c1 := cells[1].(map[string]any)
	if c1["cell_type"] != "code" {
		t.Fatalf("inserted cell type mismatch: %v", c1)
	}
	src1 := c1["source"].([]any)
	if len(src1) != 1 || src1[0] != "y = 2" {
		t.Fatalf("inserted cell source mismatch: %v", src1)
	}

	// 4. Reject non-.ipynb and path traversal
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"path":"evil.txt","edit_mode":"replace","cell_index":0,"new_source":"x"}`)); err == nil {
		t.Fatal("expected error for non-.ipynb file")
	}
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"path":"../escape.ipynb","edit_mode":"replace","cell_index":0,"new_source":"x"}`)); err == nil {
		t.Fatal("expected error for path escape")
	}
}

func TestReadFileVisionImage(t *testing.T) {
	ws := t.TempDir()
	// Minimal valid 1x1 PNG
	pngBytes := []byte{
		0x89, 0x50, 0x4e, 0x47, 0x0d, 0x0a, 0x1a, 0x0a,
		0x00, 0x00, 0x00, 0x0d, 0x49, 0x48, 0x44, 0x52,
		0x00, 0x00, 0x00, 0x01, 0x00, 0x00, 0x00, 0x01,
		0x08, 0x06, 0x00, 0x00, 0x00, 0x1f, 0x15, 0xc4,
		0x89, 0x00, 0x00, 0x00, 0x0a, 0x49, 0x44, 0x41,
		0x54, 0x78, 0x9c, 0x63, 0x00, 0x01, 0x00, 0x00,
		0x05, 0x00, 0x01, 0x0d, 0x0a, 0x2d, 0xb4, 0x00,
		0x00, 0x00, 0x00, 0x49, 0x45, 0x4e, 0x44, 0xae,
		0x42, 0x60, 0x82,
	}
	if err := os.WriteFile(filepath.Join(ws, "pixel.png"), pngBytes, 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "fake.png"), []byte("not actually a png"), 0644); err != nil {
		t.Fatal(err)
	}

	tool := NewReadFileTool(ws)
	out, err := tool.Execute(context.Background(), json.RawMessage(`{"path":"pixel.png"}`))
	if err != nil {
		t.Fatalf("read_file image failed: %v", err)
	}
	var parsed map[string]any
	if err := json.Unmarshal([]byte(out), &parsed); err != nil {
		t.Fatalf("expected JSON result for image, got %q: %v", out, err)
	}
	if parsed["type"] != "image" || parsed["mime_type"] != "image/png" || parsed["path"] != "pixel.png" {
		t.Fatalf("unexpected image result: %v", parsed)
	}

	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"path":"fake.png"}`)); err == nil {
		t.Fatal("expected error for spoofed image MIME type")
	}
}
