package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

// NotebookEditTool edits cells in Jupyter (.ipynb) notebooks atomically while
// preserving top-level notebook metadata and existing cell metadata/outputs/IDs.
type NotebookEditTool struct {
	workspace string
}

// NewNotebookEditTool creates a new NotebookEditTool bound to workspace.
func NewNotebookEditTool(workspace string) *NotebookEditTool {
	return &NotebookEditTool{workspace: workspace}
}

func (n *NotebookEditTool) Name() string            { return "notebook_edit" }
func (n *NotebookEditTool) ReadOnly() bool          { return false }
func (n *NotebookEditTool) WorkspaceConfined() bool { return true }

func (n *NotebookEditTool) Description() string {
	return "Replace, insert, or delete a cell by cell_id or cell_index in a workspace .ipynb Jupyter notebook while preserving metadata and outputs."
}

func (n *NotebookEditTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"path": map[string]any{
				"type":        "string",
				"description": "Path to the .ipynb notebook file, relative to workspace.",
			},
			"edit_mode": map[string]any{
				"type":        "string",
				"enum":        []string{"replace", "insert", "delete"},
				"description": "Edit operation: replace (default), insert, or delete.",
			},
			"cell_id": map[string]any{
				"type":        "string",
				"description": "Target cell ID. For insert, inserts after the matching cell.",
			},
			"cell_index": map[string]any{
				"type":        "integer",
				"description": "0-based target cell index (used when cell_id is omitted).",
			},
			"cell_type": map[string]any{
				"type":        "string",
				"enum":        []string{"code", "markdown", "raw"},
				"description": "Cell type (required/default 'code' for insert; optional override for replace).",
			},
			"new_source": map[string]any{
				"type":        "string",
				"description": "New cell source text (for replace and insert).",
			},
		},
		"required": []string{"path"},
	}
}

type notebookEditInput struct {
	Path      string `json:"path"`
	EditMode  string `json:"edit_mode"`
	CellID    string `json:"cell_id"`
	CellIndex *int   `json:"cell_index"`
	CellType  string `json:"cell_type"`
	NewSource string `json:"new_source"`
}

func (n *NotebookEditTool) Execute(_ context.Context, raw json.RawMessage) (string, error) {
	var input notebookEditInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}
	if !strings.EqualFold(filepath.Ext(strings.TrimSpace(input.Path)), ".ipynb") {
		return "", fmt.Errorf("notebook_edit only supports .ipynb files, got %q", input.Path)
	}

	mode := strings.ToLower(strings.TrimSpace(input.EditMode))
	if mode == "" {
		mode = "replace"
	}
	if mode != "replace" && mode != "insert" && mode != "delete" {
		return "", fmt.Errorf("invalid edit_mode %q: must be replace, insert, or delete", input.EditMode)
	}

	targetPath, err := resolvePath(n.workspace, input.Path)
	if err != nil {
		return "", err
	}
	root, err := os.OpenRoot(n.workspace)
	if err != nil {
		return "", err
	}
	defer func() { _ = root.Close() }()

	info, err := root.Lstat(targetPath)
	if err != nil {
		return "", fmt.Errorf("failed to stat notebook: %w", err)
	}
	if !info.Mode().IsRegular() {
		return "", errors.New("expected a regular file")
	}

	data, err := root.ReadFile(targetPath)
	if err != nil {
		return "", fmt.Errorf("failed to read notebook: %w", err)
	}

	var nb map[string]json.RawMessage
	if err := json.Unmarshal(data, &nb); err != nil {
		return "", fmt.Errorf("invalid notebook JSON: %w", err)
	}

	var cells []map[string]json.RawMessage
	if rawCells, ok := nb["cells"]; ok && len(rawCells) > 0 {
		if err := json.Unmarshal(rawCells, &cells); err != nil {
			return "", fmt.Errorf("invalid notebook cells array: %w", err)
		}
	}

	findCellByID := func(id string) int {
		for i, c := range cells {
			if rawID, ok := c["id"]; ok {
				var cid string
				if json.Unmarshal(rawID, &cid) == nil && cid == id {
					return i
				}
			}
		}
		return -1
	}

	resolveIndex := func() (int, error) {
		if input.CellID != "" {
			idx := findCellByID(input.CellID)
			if idx < 0 {
				return -1, fmt.Errorf("cell with id %q not found in %s", input.CellID, input.Path)
			}
			return idx, nil
		}
		if input.CellIndex != nil {
			idx := *input.CellIndex
			if idx < 0 || idx >= len(cells) {
				return -1, fmt.Errorf("cell_index %d out of range (notebook has %d cells)", idx, len(cells))
			}
			return idx, nil
		}
		return -1, errors.New("either cell_id or cell_index is required")
	}

	var summary string
	switch mode {
	case "replace":
		idx, err := resolveIndex()
		if err != nil {
			return "", err
		}
		srcJSON, err := json.Marshal(splitNotebookSource(input.NewSource))
		if err != nil {
			return "", err
		}
		cells[idx]["source"] = srcJSON
		if input.CellType != "" {
			ct, err := validateNotebookCellType(input.CellType)
			if err != nil {
				return "", err
			}
			ctJSON, _ := json.Marshal(ct)
			cells[idx]["cell_type"] = ctJSON
		}
		summary = fmt.Sprintf("Replaced cell %d in %s", idx, input.Path)

	case "insert":
		ct := input.CellType
		if ct == "" {
			ct = "code"
		}
		ct, err := validateNotebookCellType(ct)
		if err != nil {
			return "", err
		}
		insertIdx := len(cells)
		if input.CellID != "" {
			idx := findCellByID(input.CellID)
			if idx < 0 {
				return "", fmt.Errorf("cell with id %q not found in %s", input.CellID, input.Path)
			}
			insertIdx = idx + 1
		} else if input.CellIndex != nil {
			insertIdx = *input.CellIndex
			if insertIdx < 0 || insertIdx > len(cells) {
				return "", fmt.Errorf("cell_index %d out of range for insert (notebook has %d cells)", insertIdx, len(cells))
			}
		}
		newCell := map[string]json.RawMessage{
			"cell_type": mustMarshalJSON(ct),
			"metadata":  json.RawMessage(`{}`),
			"source":    mustMarshalJSON(splitNotebookSource(input.NewSource)),
		}
		if ct == "code" {
			newCell["execution_count"] = json.RawMessage(`null`)
			newCell["outputs"] = json.RawMessage(`[]`)
		}
		cells = append(cells, nil)
		copy(cells[insertIdx+1:], cells[insertIdx:])
		cells[insertIdx] = newCell
		summary = fmt.Sprintf("Inserted %s cell at index %d in %s", ct, insertIdx, input.Path)

	case "delete":
		idx, err := resolveIndex()
		if err != nil {
			return "", err
		}
		cells = append(cells[:idx], cells[idx+1:]...)
		summary = fmt.Sprintf("Deleted cell %d in %s", idx, input.Path)
	}

	cellsJSON, err := json.Marshal(cells)
	if err != nil {
		return "", err
	}
	nb["cells"] = cellsJSON

	outBytes, err := json.MarshalIndent(nb, "", " ")
	if err != nil {
		return "", err
	}
	outBytes = append(outBytes, '\n')

	if err := replaceFile(root, targetPath, outBytes); err != nil {
		return "", fmt.Errorf("failed to write notebook: %w", err)
	}
	return summary, nil
}

func validateNotebookCellType(ct string) (string, error) {
	norm := strings.ToLower(strings.TrimSpace(ct))
	switch norm {
	case "code", "markdown", "raw":
		return norm, nil
	default:
		return "", fmt.Errorf("invalid cell_type %q: must be code, markdown, or raw", ct)
	}
}

func splitNotebookSource(src string) []string {
	if src == "" {
		return []string{}
	}
	lines := strings.SplitAfter(src, "\n")
	if len(lines) > 0 && lines[len(lines)-1] == "" {
		lines = lines[:len(lines)-1]
	}
	return lines
}

func mustMarshalJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}
