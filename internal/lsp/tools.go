package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"

	"github.com/hoangndst/buddy-agent/internal/tools"
)

const (
	defaultReferencesLimit = 50
	maxReferencesLimit     = 200
	definitionContextLines = 2
)

// Compile-time assertions that all 9 LSP tools satisfy internal/tools.Tool.
var (
	_ tools.Tool = (*DiagnosticsTool)(nil)
	_ tools.Tool = (*DefinitionTool)(nil)
	_ tools.Tool = (*ReferencesTool)(nil)
	_ tools.Tool = (*HoverTool)(nil)
	_ tools.Tool = (*DocumentSymbolsTool)(nil)
	_ tools.Tool = (*WorkspaceSymbolsTool)(nil)
	_ tools.Tool = (*RenameTool)(nil)
	_ tools.Tool = (*CodeActionsTool)(nil)
	_ tools.Tool = (*WorkspaceDiagnosticsTool)(nil)
)

// NewTools creates all 9 workspace-confined LSP tools backed by the shared Manager.
func NewTools(manager *Manager, workspace string) []tools.Tool {
	return []tools.Tool{
		NewDiagnosticsTool(manager, workspace),
		NewDefinitionTool(manager, workspace),
		NewReferencesTool(manager, workspace),
		NewHoverTool(manager, workspace),
		NewDocumentSymbolsTool(manager, workspace),
		NewWorkspaceSymbolsTool(manager, workspace),
		NewRenameTool(manager, workspace),
		NewCodeActionsTool(manager, workspace),
		NewWorkspaceDiagnosticsTool(manager, workspace),
	}
}

// RegisterTools registers all 9 LSP tools into a Buddy tool registry.
func RegisterTools(registry *tools.Registry, manager *Manager, workspace string) {
	if registry == nil || manager == nil {
		return
	}
	for _, t := range NewTools(manager, workspace) {
		registry.Register(t)
	}
}

// DiagnosticsTool returns LSP diagnostics for a file or the workspace.
type DiagnosticsTool struct {
	manager   *Manager
	workspace string
}

// NewDiagnosticsTool creates a new lsp_diagnostics tool bound to workspace.
func NewDiagnosticsTool(manager *Manager, workspace string) *DiagnosticsTool {
	return &DiagnosticsTool{manager: manager, workspace: workspace}
}

func (t *DiagnosticsTool) Name() string { return "lsp_diagnostics" }

func (t *DiagnosticsTool) Description() string {
	return "Get compiler/typechecker diagnostics (errors, warnings, hints) from the workspace language server for a specific file or across the workspace."
}

func (t *DiagnosticsTool) ReadOnly() bool          { return true }
func (t *DiagnosticsTool) WorkspaceConfined() bool { return true }

func (t *DiagnosticsTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"file": map[string]any{
				"type":        "string",
				"description": "Optional path to a file relative to the workspace. If omitted, returns cached diagnostics across active language servers in the workspace.",
			},
		},
	}
}

type diagnosticsInput struct {
	File string `json:"file"`
}

func (t *DiagnosticsTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	if t.manager == nil {
		return "LSP unavailable: language server manager is not configured.", nil
	}

	var input diagnosticsInput
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &input); err != nil {
			return "", fmt.Errorf("invalid arguments: %w", err)
		}
	}

	absWorkspace, err := canonicalWorkspaceRoot(t.workspace)
	if err != nil {
		return "", err
	}

	var absFile string
	if strings.TrimSpace(input.File) != "" {
		absFile, _, err = resolveWorkspacePath(absWorkspace, input.File)
		if err != nil {
			return "", err
		}
	}

	results, err := t.manager.Diagnostics(ctx, absWorkspace, absFile)
	if err != nil {
		if msg, ok := unavailableMessage(err); ok {
			return msg, nil
		}
		return "", err
	}

	var sb strings.Builder
	total := 0
	for _, fd := range results {
		displayPath := displayWorkspacePath(absWorkspace, fd.Path)
		for _, d := range fd.Diagnostics {
			total++
			line := d.Range.Start.Line + 1
			col := d.Range.Start.Character + 1
			sev := d.Severity.String()
			if d.Source != "" {
				fmt.Fprintf(&sb, "%s:%d:%d [%s] (%s) %s\n", displayPath, line, col, sev, d.Source, singleLine(d.Message))
			} else {
				fmt.Fprintf(&sb, "%s:%d:%d [%s] %s\n", displayPath, line, col, sev, singleLine(d.Message))
			}
		}
	}

	if total == 0 {
		if strings.TrimSpace(input.File) != "" {
			return fmt.Sprintf("No diagnostics reported for %s.", input.File), nil
		}
		return "No cached workspace diagnostics reported.", nil
	}
	return strings.TrimRight(sb.String(), "\n"), nil
}

// DefinitionTool resolves symbol definitions via LSP.
type DefinitionTool struct {
	manager   *Manager
	workspace string
}

// NewDefinitionTool creates a new lsp_definition tool bound to workspace.
func NewDefinitionTool(manager *Manager, workspace string) *DefinitionTool {
	return &DefinitionTool{manager: manager, workspace: workspace}
}

func (t *DefinitionTool) Name() string { return "lsp_definition" }

func (t *DefinitionTool) Description() string {
	return "Go to the definition of a symbol at a given 1-based file, line, and character position, returning target location(s) and code snippets."
}

func (t *DefinitionTool) ReadOnly() bool          { return true }
func (t *DefinitionTool) WorkspaceConfined() bool { return true }

func (t *DefinitionTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"file": map[string]any{
				"type":        "string",
				"description": "Path to the file, relative to the workspace.",
			},
			"line": map[string]any{
				"type":        "integer",
				"description": "1-based line number of the symbol.",
			},
			"character": map[string]any{
				"type":        "integer",
				"description": "1-based column/character offset on the line.",
			},
		},
		"required": []string{"file", "line", "character"},
	}
}

type positionInput struct {
	File      string `json:"file"`
	Line      int    `json:"line"`
	Character int    `json:"character"`
}

func (t *DefinitionTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	if t.manager == nil {
		return "LSP unavailable: language server manager is not configured.", nil
	}

	var input positionInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}
	if input.Line < 1 || input.Character < 1 {
		return "", errors.New("line and character must be 1-based positive integers")
	}

	absWorkspace, err := canonicalWorkspaceRoot(t.workspace)
	if err != nil {
		return "", err
	}
	absFile, _, err := resolveWorkspacePath(absWorkspace, input.File)
	if err != nil {
		return "", err
	}

	locs, err := t.manager.Definition(ctx, absWorkspace, absFile, input.Line-1, input.Character-1)
	if err != nil {
		if msg, ok := unavailableMessage(err); ok {
			return msg, nil
		}
		return "", err
	}

	if len(locs) == 0 {
		return fmt.Sprintf("No definition found at %s:%d:%d.", input.File, input.Line, input.Character), nil
	}

	var sb strings.Builder
	for i, loc := range locs {
		if i > 0 {
			sb.WriteString("\n")
		}
		targetPath, err := URIToFilePath(loc.URI)
		if err != nil {
			targetPath = loc.URI
		}
		displayPath := displayWorkspacePath(absWorkspace, targetPath)
		targetLine := loc.Range.Start.Line + 1
		targetCol := loc.Range.Start.Character + 1
		fmt.Fprintf(&sb, "%s:%d:%d\n", displayPath, targetLine, targetCol)

		// Only read code snippets from files strictly inside the workspace (via os.OpenRoot).
		if _, safeRel, err := resolveWorkspacePath(absWorkspace, targetPath); err == nil {
			if snippet := readLineSnippet(absWorkspace, safeRel, targetLine, definitionContextLines); snippet != "" {
				sb.WriteString(snippet)
				sb.WriteString("\n")
			}
		}
	}
	return strings.TrimRight(sb.String(), "\n"), nil
}

// ReferencesTool lists symbol references via LSP.
type ReferencesTool struct {
	manager   *Manager
	workspace string
}

// NewReferencesTool creates a new lsp_references tool bound to workspace.
func NewReferencesTool(manager *Manager, workspace string) *ReferencesTool {
	return &ReferencesTool{manager: manager, workspace: workspace}
}

func (t *ReferencesTool) Name() string { return "lsp_references" }

func (t *ReferencesTool) Description() string {
	return "Find all references to a symbol at a given 1-based file, line, and character position (capped list)."
}

func (t *ReferencesTool) ReadOnly() bool          { return true }
func (t *ReferencesTool) WorkspaceConfined() bool { return true }

func (t *ReferencesTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"file": map[string]any{
				"type":        "string",
				"description": "Path to the file, relative to the workspace.",
			},
			"line": map[string]any{
				"type":        "integer",
				"description": "1-based line number of the symbol.",
			},
			"character": map[string]any{
				"type":        "integer",
				"description": "1-based column/character offset on the line.",
			},
			"include_declaration": map[string]any{
				"type":        "boolean",
				"description": "Whether to include the symbol's declaration in results. Defaults to true.",
			},
			"limit": map[string]any{
				"type":        "integer",
				"description": "Maximum number of references to return (default 50, max 200).",
			},
		},
		"required": []string{"file", "line", "character"},
	}
}

type referencesInput struct {
	File               string `json:"file"`
	Line               int    `json:"line"`
	Character          int    `json:"character"`
	IncludeDeclaration *bool  `json:"include_declaration"`
	Limit              int    `json:"limit"`
}

func (t *ReferencesTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	if t.manager == nil {
		return "LSP unavailable: language server manager is not configured.", nil
	}

	var input referencesInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}
	if input.Line < 1 || input.Character < 1 {
		return "", errors.New("line and character must be 1-based positive integers")
	}

	includeDecl := true
	if input.IncludeDeclaration != nil {
		includeDecl = *input.IncludeDeclaration
	}
	limit := input.Limit
	if limit <= 0 {
		limit = defaultReferencesLimit
	}
	if limit > maxReferencesLimit {
		limit = maxReferencesLimit
	}

	absWorkspace, err := canonicalWorkspaceRoot(t.workspace)
	if err != nil {
		return "", err
	}
	absFile, _, err := resolveWorkspacePath(absWorkspace, input.File)
	if err != nil {
		return "", err
	}

	locs, err := t.manager.References(ctx, absWorkspace, absFile, input.Line-1, input.Character-1, includeDecl)
	if err != nil {
		if msg, ok := unavailableMessage(err); ok {
			return msg, nil
		}
		return "", err
	}

	if len(locs) == 0 {
		return fmt.Sprintf("No references found at %s:%d:%d.", input.File, input.Line, input.Character), nil
	}

	total := len(locs)
	shown := locs
	if len(shown) > limit {
		shown = shown[:limit]
	}

	var sb strings.Builder
	for _, loc := range shown {
		targetPath, err := URIToFilePath(loc.URI)
		if err != nil {
			targetPath = loc.URI
		}
		displayPath := displayWorkspacePath(absWorkspace, targetPath)
		targetLine := loc.Range.Start.Line + 1
		targetCol := loc.Range.Start.Character + 1

		preview := ""
		if _, safeRel, err := resolveWorkspacePath(absWorkspace, targetPath); err == nil {
			preview = readSingleLine(absWorkspace, safeRel, targetLine)
		}
		if preview != "" {
			fmt.Fprintf(&sb, "%s:%d:%d: %s\n", displayPath, targetLine, targetCol, preview)
		} else {
			fmt.Fprintf(&sb, "%s:%d:%d\n", displayPath, targetLine, targetCol)
		}
	}

	if total > len(shown) {
		fmt.Fprintf(&sb, "... (%d more references omitted; showing %d of %d)", total-len(shown), len(shown), total)
	}
	return strings.TrimRight(sb.String(), "\n"), nil
}

// HoverTool returns type signature and documentation info via LSP.
type HoverTool struct {
	manager   *Manager
	workspace string
}

// NewHoverTool creates a new lsp_hover tool bound to workspace.
func NewHoverTool(manager *Manager, workspace string) *HoverTool {
	return &HoverTool{manager: manager, workspace: workspace}
}

func (t *HoverTool) Name() string { return "lsp_hover" }

func (t *HoverTool) Description() string {
	return "Get type signature and documentation hover information for a symbol at a given 1-based file, line, and character position."
}

func (t *HoverTool) ReadOnly() bool          { return true }
func (t *HoverTool) WorkspaceConfined() bool { return true }

func (t *HoverTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"file": map[string]any{
				"type":        "string",
				"description": "Path to the file, relative to the workspace.",
			},
			"line": map[string]any{
				"type":        "integer",
				"description": "1-based line number of the symbol.",
			},
			"character": map[string]any{
				"type":        "integer",
				"description": "1-based column/character offset on the line.",
			},
		},
		"required": []string{"file", "line", "character"},
	}
}

func (t *HoverTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	if t.manager == nil {
		return "LSP unavailable: language server manager is not configured.", nil
	}

	var input positionInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}
	if input.Line < 1 || input.Character < 1 {
		return "", errors.New("line and character must be 1-based positive integers")
	}

	absWorkspace, err := canonicalWorkspaceRoot(t.workspace)
	if err != nil {
		return "", err
	}
	absFile, _, err := resolveWorkspacePath(absWorkspace, input.File)
	if err != nil {
		return "", err
	}

	text, err := t.manager.Hover(ctx, absWorkspace, absFile, input.Line-1, input.Character-1)
	if err != nil {
		if msg, ok := unavailableMessage(err); ok {
			return msg, nil
		}
		return "", err
	}

	if strings.TrimSpace(text) == "" {
		return fmt.Sprintf("No hover information available at %s:%d:%d.", input.File, input.Line, input.Character), nil
	}
	return text, nil
}

func unavailableMessage(err error) (string, bool) {
	if errors.Is(err, ErrServerUnavailable) || errors.Is(err, ErrUnsupportedLanguage) {
		return fmt.Sprintf("LSP unavailable: %v", err), true
	}
	return "", false
}

// resolveWorkspacePath ensures path stays strictly within absWorkspace, including after symlink resolution.
func resolveWorkspacePath(absWorkspace, path string) (string, string, error) {
	if strings.TrimSpace(path) == "" {
		return "", "", errors.New("file path cannot be empty")
	}

	var target string
	if filepath.IsAbs(path) {
		target = filepath.Clean(path)
	} else {
		target = filepath.Clean(filepath.Join(absWorkspace, path))
	}

	rel, err := filepath.Rel(absWorkspace, target)
	if err != nil || !filepath.IsLocal(rel) {
		return "", "", fmt.Errorf("access denied: path %q is outside workspace directory", path)
	}

	resolved, evalErr := filepath.EvalSymlinks(target)
	if evalErr == nil {
		resolvedRel, relErr := filepath.Rel(absWorkspace, resolved)
		if relErr != nil || !filepath.IsLocal(resolvedRel) {
			return "", "", fmt.Errorf("access denied: path %q resolves outside workspace directory", path)
		}
		return resolved, resolvedRel, nil
	}

	// Reject broken symlinks (whose target may escape the workspace) and any non-ErrNotExist error.
	if info, lstatErr := os.Lstat(target); lstatErr == nil && info.Mode()&os.ModeSymlink != 0 {
		return "", "", fmt.Errorf("access denied: symlink %q cannot be resolved within workspace", path)
	}
	if !errors.Is(evalErr, os.ErrNotExist) {
		return "", "", fmt.Errorf("access denied: failed to resolve path %q: %w", path, evalErr)
	}

	// For a non-existent path, verify its nearest existing ancestor does not escape the workspace via symlink.
	parent := filepath.Dir(target)
	for parent != absWorkspace && parent != filepath.Dir(parent) {
		if resolvedParent, pErr := filepath.EvalSymlinks(parent); pErr == nil {
			parentRel, relErr := filepath.Rel(absWorkspace, resolvedParent)
			if relErr != nil || !filepath.IsLocal(parentRel) {
				return "", "", fmt.Errorf("access denied: parent of %q resolves outside workspace directory", path)
			}
			break
		}
		parent = filepath.Dir(parent)
	}

	return target, rel, nil
}

func displayWorkspacePath(absWorkspace, path string) string {
	if rel, err := filepath.Rel(absWorkspace, path); err == nil && filepath.IsLocal(rel) {
		return filepath.ToSlash(rel)
	}
	return path
}

func readLineSnippet(absWorkspace, relFile string, centerLine, contextLines int) string {
	root, err := os.OpenRoot(absWorkspace)
	if err != nil {
		return ""
	}
	defer func() { _ = root.Close() }()

	f, err := root.Open(relFile)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()

	startLine := centerLine - contextLines
	if startLine < 1 {
		startLine = 1
	}
	endLine := centerLine + contextLines

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	var sb strings.Builder
	cur := 0
	for scanner.Scan() {
		cur++
		if cur < startLine {
			continue
		}
		if cur > endLine {
			break
		}
		marker := " "
		if cur == centerLine {
			marker = ">"
		}
		fmt.Fprintf(&sb, "%s %4d | %s\n", marker, cur, scanner.Text())
	}
	return strings.TrimRight(sb.String(), "\n")
}

func readSingleLine(absWorkspace, relFile string, targetLine int) string {
	root, err := os.OpenRoot(absWorkspace)
	if err != nil {
		return ""
	}
	defer func() { _ = root.Close() }()

	f, err := root.Open(relFile)
	if err != nil {
		return ""
	}
	defer func() { _ = f.Close() }()

	scanner := bufio.NewScanner(f)
	scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
	cur := 0
	for scanner.Scan() {
		cur++
		if cur == targetLine {
			return strings.TrimSpace(scanner.Text())
		}
	}
	return ""
}

func singleLine(s string) string {
	return strings.Join(strings.Fields(s), " ")
}

const maxSymbolsLimit = 200

// SymbolKind mirrors LSP SymbolKind integer values.
type SymbolKind int

// String returns a human-readable label for common LSP SymbolKind values.
func (k SymbolKind) String() string {
	switch k {
	case 1:
		return "File"
	case 2:
		return "Module"
	case 3:
		return "Namespace"
	case 4:
		return "Package"
	case 5:
		return "Class"
	case 6:
		return "Method"
	case 7:
		return "Property"
	case 8:
		return "Field"
	case 9:
		return "Constructor"
	case 10:
		return "Enum"
	case 11:
		return "Interface"
	case 12:
		return "Function"
	case 13:
		return "Variable"
	case 14:
		return "Constant"
	case 15:
		return "String"
	case 16:
		return "Number"
	case 17:
		return "Boolean"
	case 18:
		return "Array"
	case 19:
		return "Object"
	case 20:
		return "Key"
	case 21:
		return "Null"
	case 22:
		return "EnumMember"
	case 23:
		return "Struct"
	case 24:
		return "Event"
	case 25:
		return "Operator"
	case 26:
		return "TypeParameter"
	default:
		return "Symbol"
	}
}

// DocumentSymbol represents a hierarchical symbol returned by textDocument/documentSymbol.
type DocumentSymbol struct {
	Name           string           `json:"name"`
	Detail         string           `json:"detail,omitempty"`
	Kind           SymbolKind       `json:"kind"`
	Range          Range            `json:"range"`
	SelectionRange Range            `json:"selectionRange"`
	Children       []DocumentSymbol `json:"children,omitempty"`
}

// SymbolInformation represents a flat symbol entry returned by documentSymbol or workspace/symbol.
type SymbolInformation struct {
	Name          string     `json:"name"`
	Kind          SymbolKind `json:"kind"`
	Location      Location   `json:"location"`
	ContainerName string     `json:"containerName,omitempty"`
}

// DocumentSymbolParams is sent for textDocument/documentSymbol requests.
type DocumentSymbolParams struct {
	TextDocument TextDocumentIdentifier `json:"textDocument"`
}

// WorkspaceSymbolParams is sent for workspace/symbol requests.
type WorkspaceSymbolParams struct {
	Query string `json:"query"`
}

// DocumentSymbols queries textDocument/documentSymbol for filePath, supporting both
// hierarchical []DocumentSymbol and flat []SymbolInformation responses.
func (m *Manager) DocumentSymbols(ctx context.Context, workspaceRoot, filePath string) ([]DocumentSymbol, []SymbolInformation, error) {
	root, err := canonicalWorkspaceRoot(workspaceRoot)
	if err != nil {
		return nil, nil, err
	}
	inst, uri, _, _, err := m.syncDocument(ctx, root, filePath)
	if err != nil {
		return nil, nil, err
	}

	reqCtx, cancel := m.withRequestTimeout(ctx)
	defer cancel()

	var raw json.RawMessage
	if err := inst.client.Call(reqCtx, "textDocument/documentSymbol", DocumentSymbolParams{
		TextDocument: TextDocumentIdentifier{URI: uri},
	}, &raw); err != nil {
		m.evictIfDead(inst)
		return nil, nil, fmt.Errorf("textDocument/documentSymbol: %w", err)
	}
	inst.touch()
	return parseDocumentSymbols(raw)
}

func parseDocumentSymbols(raw json.RawMessage) ([]DocumentSymbol, []SymbolInformation, error) {
	trimmed := strings.TrimSpace(string(raw))
	if trimmed == "" || trimmed == "null" || trimmed == "[]" {
		return nil, nil, nil
	}
	var probes []struct {
		Location *Location `json:"location"`
	}
	if err := json.Unmarshal(raw, &probes); err != nil {
		return nil, nil, fmt.Errorf("unmarshal documentSymbol response: %w", err)
	}
	if len(probes) > 0 && probes[0].Location != nil {
		var flat []SymbolInformation
		if err := json.Unmarshal(raw, &flat); err != nil {
			return nil, nil, fmt.Errorf("unmarshal SymbolInformation list: %w", err)
		}
		return nil, flat, nil
	}
	var tree []DocumentSymbol
	if err := json.Unmarshal(raw, &tree); err != nil {
		return nil, nil, fmt.Errorf("unmarshal DocumentSymbol list: %w", err)
	}
	return tree, nil, nil
}

// WorkspaceSymbols queries workspace/symbol across all active language servers for workspaceRoot.
func (m *Manager) WorkspaceSymbols(ctx context.Context, workspaceRoot, query string) ([]SymbolInformation, error) {
	root, err := canonicalWorkspaceRoot(workspaceRoot)
	if err != nil {
		return nil, err
	}

	m.mu.Lock()
	var instances []*serverInstance
	for key, inst := range m.active {
		if key.workspaceRoot == root && inst.client.Alive() {
			instances = append(instances, inst)
		}
	}
	m.mu.Unlock()

	if len(instances) == 0 {
		return nil, fmt.Errorf("%w: no active language server for workspace", ErrServerUnavailable)
	}

	reqCtx, cancel := m.withRequestTimeout(ctx)
	defer cancel()

	var all []SymbolInformation
	for _, inst := range instances {
		var syms []SymbolInformation
		if err := inst.client.Call(reqCtx, "workspace/symbol", WorkspaceSymbolParams{Query: query}, &syms); err != nil {
			m.evictIfDead(inst)
			return nil, fmt.Errorf("workspace/symbol: %w", err)
		}
		inst.touch()
		all = append(all, syms...)
	}
	return all, nil
}

// DocumentSymbolsTool lists symbols declared in a file via textDocument/documentSymbol.
type DocumentSymbolsTool struct {
	manager   *Manager
	workspace string
}

// NewDocumentSymbolsTool creates a new lsp_document_symbols tool bound to workspace.
func NewDocumentSymbolsTool(manager *Manager, workspace string) *DocumentSymbolsTool {
	return &DocumentSymbolsTool{manager: manager, workspace: workspace}
}

func (t *DocumentSymbolsTool) Name() string { return "lsp_document_symbols" }

func (t *DocumentSymbolsTool) Description() string {
	return "List symbols (functions, types, methods, variables) declared in a workspace file via LSP textDocument/documentSymbol."
}

func (t *DocumentSymbolsTool) ReadOnly() bool          { return true }
func (t *DocumentSymbolsTool) WorkspaceConfined() bool { return true }

func (t *DocumentSymbolsTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"file": map[string]any{
				"type":        "string",
				"description": "Path to the file, relative to the workspace.",
			},
		},
		"required": []string{"file"},
	}
}

type documentSymbolsInput struct {
	File string `json:"file"`
}

func (t *DocumentSymbolsTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	if t.manager == nil {
		return "LSP unavailable: language server manager is not configured.", nil
	}

	var input documentSymbolsInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}

	absWorkspace, err := canonicalWorkspaceRoot(t.workspace)
	if err != nil {
		return "", err
	}
	absFile, _, err := resolveWorkspacePath(absWorkspace, input.File)
	if err != nil {
		return "", err
	}

	tree, flat, err := t.manager.DocumentSymbols(ctx, absWorkspace, absFile)
	if err != nil {
		if msg, ok := unavailableMessage(err); ok {
			return msg, nil
		}
		return "", err
	}

	if len(tree) == 0 && len(flat) == 0 {
		return fmt.Sprintf("No symbols found in %s.", input.File), nil
	}

	var sb strings.Builder
	count := 0
	var writeTree func(syms []DocumentSymbol, depth int)
	writeTree = func(syms []DocumentSymbol, depth int) {
		for _, s := range syms {
			if count >= maxSymbolsLimit {
				return
			}
			count++
			indent := strings.Repeat("  ", depth)
			line := s.SelectionRange.Start.Line + 1
			if s.SelectionRange == (Range{}) {
				line = s.Range.Start.Line + 1
			}
			if s.Detail != "" {
				fmt.Fprintf(&sb, "%s- %s [%s] (%s) line %d\n", indent, s.Name, s.Kind.String(), singleLine(s.Detail), line)
			} else {
				fmt.Fprintf(&sb, "%s- %s [%s] line %d\n", indent, s.Name, s.Kind.String(), line)
			}
			if len(s.Children) > 0 {
				writeTree(s.Children, depth+1)
			}
		}
	}

	if len(tree) > 0 {
		writeTree(tree, 0)
	} else {
		for _, s := range flat {
			if count >= maxSymbolsLimit {
				break
			}
			count++
			line := s.Location.Range.Start.Line + 1
			if s.ContainerName != "" {
				fmt.Fprintf(&sb, "- %s.%s [%s] line %d\n", s.ContainerName, s.Name, s.Kind.String(), line)
			} else {
				fmt.Fprintf(&sb, "- %s [%s] line %d\n", s.Name, s.Kind.String(), line)
			}
		}
	}

	if count >= maxSymbolsLimit {
		fmt.Fprintf(&sb, "... (output capped at %d symbols)", maxSymbolsLimit)
	}
	return strings.TrimRight(sb.String(), "\n"), nil
}

// WorkspaceSymbolsTool searches symbols across active language servers via workspace/symbol.
type WorkspaceSymbolsTool struct {
	manager   *Manager
	workspace string
}

// NewWorkspaceSymbolsTool creates a new lsp_workspace_symbols tool bound to workspace.
func NewWorkspaceSymbolsTool(manager *Manager, workspace string) *WorkspaceSymbolsTool {
	return &WorkspaceSymbolsTool{manager: manager, workspace: workspace}
}

func (t *WorkspaceSymbolsTool) Name() string { return "lsp_workspace_symbols" }

func (t *WorkspaceSymbolsTool) Description() string {
	return "Search for symbols across the workspace using active LSP language servers (workspace/symbol)."
}

func (t *WorkspaceSymbolsTool) ReadOnly() bool          { return true }
func (t *WorkspaceSymbolsTool) WorkspaceConfined() bool { return true }

func (t *WorkspaceSymbolsTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"query": map[string]any{
				"type":        "string",
				"description": "Symbol name query string (empty string lists available workspace symbols).",
			},
			"limit": map[string]any{
				"type":        "integer",
				"description": "Maximum number of symbols to return (default 50, max 200).",
			},
		},
	}
}

type workspaceSymbolsInput struct {
	Query string `json:"query"`
	Limit int    `json:"limit"`
}

func (t *WorkspaceSymbolsTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	if t.manager == nil {
		return "LSP unavailable: language server manager is not configured.", nil
	}

	var input workspaceSymbolsInput
	if len(raw) > 0 && string(raw) != "null" {
		if err := json.Unmarshal(raw, &input); err != nil {
			return "", fmt.Errorf("invalid arguments: %w", err)
		}
	}

	limit := input.Limit
	if limit <= 0 {
		limit = defaultReferencesLimit
	}
	if limit > maxSymbolsLimit {
		limit = maxSymbolsLimit
	}

	absWorkspace, err := canonicalWorkspaceRoot(t.workspace)
	if err != nil {
		return "", err
	}

	syms, err := t.manager.WorkspaceSymbols(ctx, absWorkspace, input.Query)
	if err != nil {
		if msg, ok := unavailableMessage(err); ok {
			return msg, nil
		}
		return "", err
	}

	if len(syms) == 0 {
		return fmt.Sprintf("No workspace symbols found for query %q.", input.Query), nil
	}

	total := len(syms)
	shown := syms
	if len(shown) > limit {
		shown = shown[:limit]
	}

	var sb strings.Builder
	for _, s := range shown {
		targetPath, err := URIToFilePath(s.Location.URI)
		if err != nil {
			targetPath = s.Location.URI
		}
		displayPath := displayWorkspacePath(absWorkspace, targetPath)
		line := s.Location.Range.Start.Line + 1
		col := s.Location.Range.Start.Character + 1
		if s.ContainerName != "" {
			fmt.Fprintf(&sb, "%s.%s [%s] %s:%d:%d\n", s.ContainerName, s.Name, s.Kind.String(), displayPath, line, col)
		} else {
			fmt.Fprintf(&sb, "%s [%s] %s:%d:%d\n", s.Name, s.Kind.String(), displayPath, line, col)
		}
	}

	if total > len(shown) {
		fmt.Fprintf(&sb, "... (%d more symbols omitted; showing %d of %d)", total-len(shown), len(shown), total)
	}
	return strings.TrimRight(sb.String(), "\n"), nil
}

// TextEdit represents a single LSP text edit replacing Range with NewText.
type TextEdit struct {
	Range   Range  `json:"range"`
	NewText string `json:"newText"`
}

// TextDocumentEdit groups edits for a single versioned document.
type TextDocumentEdit struct {
	TextDocument VersionedTextDocumentIdentifier `json:"textDocument"`
	Edits        []TextEdit                      `json:"edits"`
}

// WorkspaceEdit represents edits across one or more documents returned by rename or codeAction.
type WorkspaceEdit struct {
	Changes         map[string][]TextEdit `json:"changes,omitempty"`
	DocumentChanges []TextDocumentEdit    `json:"documentChanges,omitempty"`
}

// RenameParams is sent for textDocument/rename requests.
type RenameParams struct {
	TextDocument TextDocumentIdentifier `json:"textDocument"`
	Position     Position               `json:"position"`
	NewName      string                 `json:"newName"`
}

// CodeActionContext provides diagnostic context for textDocument/codeAction requests.
type CodeActionContext struct {
	Diagnostics []Diagnostic `json:"diagnostics"`
}

// CodeActionParams is sent for textDocument/codeAction requests.
type CodeActionParams struct {
	TextDocument TextDocumentIdentifier `json:"textDocument"`
	Range        Range                  `json:"range"`
	Context      CodeActionContext      `json:"context"`
}

// Command represents an LSP executable command.
type Command struct {
	Title     string `json:"title"`
	Command   string `json:"command"`
	Arguments []any  `json:"arguments,omitempty"`
}

// CodeAction represents a fix or refactoring returned by textDocument/codeAction.
type CodeAction struct {
	Title       string         `json:"title"`
	Kind        string         `json:"kind,omitempty"`
	IsPreferred bool           `json:"isPreferred,omitempty"`
	Edit        *WorkspaceEdit `json:"edit,omitempty"`
	Command     *Command       `json:"command,omitempty"`
}

// Rename queries textDocument/rename for the symbol at (line, character) (0-based).
func (m *Manager) Rename(ctx context.Context, workspaceRoot, filePath string, line, character int, newName string) (*WorkspaceEdit, error) {
	root, err := canonicalWorkspaceRoot(workspaceRoot)
	if err != nil {
		return nil, err
	}
	inst, uri, _, _, err := m.syncDocument(ctx, root, filePath)
	if err != nil {
		return nil, err
	}

	reqCtx, cancel := m.withRequestTimeout(ctx)
	defer cancel()

	var edit *WorkspaceEdit
	if err := inst.client.Call(reqCtx, "textDocument/rename", RenameParams{
		TextDocument: TextDocumentIdentifier{URI: uri},
		Position:     Position{Line: line, Character: character},
		NewName:      newName,
	}, &edit); err != nil {
		m.evictIfDead(inst)
		return nil, fmt.Errorf("textDocument/rename: %w", err)
	}
	inst.touch()
	return edit, nil
}

// CodeActions queries textDocument/codeAction for rng (0-based) in filePath.
func (m *Manager) CodeActions(ctx context.Context, workspaceRoot, filePath string, rng Range) ([]CodeAction, error) {
	root, err := canonicalWorkspaceRoot(workspaceRoot)
	if err != nil {
		return nil, err
	}
	inst, uri, _, _, err := m.syncDocument(ctx, root, filePath)
	if err != nil {
		return nil, err
	}

	// Include any cached diagnostics overlapping the target range as context.
	inst.diagMu.Lock()
	cached := inst.diagnostics[uri]
	inst.diagMu.Unlock()
	diags := make([]Diagnostic, 0, len(cached))
	for _, d := range cached {
		if rangesOverlap(d.Range, rng) {
			diags = append(diags, d)
		}
	}

	reqCtx, cancel := m.withRequestTimeout(ctx)
	defer cancel()

	var rawItems []json.RawMessage
	if err := inst.client.Call(reqCtx, "textDocument/codeAction", CodeActionParams{
		TextDocument: TextDocumentIdentifier{URI: uri},
		Range:        rng,
		Context:      CodeActionContext{Diagnostics: diags},
	}, &rawItems); err != nil {
		m.evictIfDead(inst)
		return nil, fmt.Errorf("textDocument/codeAction: %w", err)
	}
	inst.touch()

	actions := make([]CodeAction, 0, len(rawItems))
	for _, rawItem := range rawItems {
		var ca CodeAction
		if err := json.Unmarshal(rawItem, &ca); err != nil {
			continue
		}
		// Plain Command responses have a "command" string instead of an object.
		if ca.Command == nil {
			var cmd Command
			if err := json.Unmarshal(rawItem, &cmd); err == nil && cmd.Command != "" {
				ca.Title = cmd.Title
				ca.Command = &cmd
			}
		}
		if ca.Title != "" {
			actions = append(actions, ca)
		}
	}
	return actions, nil
}

func rangesOverlap(a, b Range) bool {
	if a.End.Line < b.Start.Line || (a.End.Line == b.Start.Line && a.End.Character < b.Start.Character) {
		return false
	}
	if b.End.Line < a.Start.Line || (b.End.Line == a.Start.Line && b.End.Character < a.Start.Character) {
		return false
	}
	return true
}

// RenameTool computes structured symbol rename edits via textDocument/rename.
type RenameTool struct {
	manager   *Manager
	workspace string
}

// NewRenameTool creates a new lsp_rename tool bound to workspace.
func NewRenameTool(manager *Manager, workspace string) *RenameTool {
	return &RenameTool{manager: manager, workspace: workspace}
}

func (t *RenameTool) Name() string { return "lsp_rename" }

func (t *RenameTool) Description() string {
	return "Rename a symbol across the workspace using LSP textDocument/rename. Returns a preview by default; set apply=true to atomically write edits inside the workspace."
}

func (t *RenameTool) ReadOnly() bool          { return false }
func (t *RenameTool) WorkspaceConfined() bool { return true }

func (t *RenameTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"file": map[string]any{
				"type":        "string",
				"description": "Path to the file, relative to the workspace.",
			},
			"line": map[string]any{
				"type":        "integer",
				"description": "1-based line number of the symbol.",
			},
			"character": map[string]any{
				"type":        "integer",
				"description": "1-based column/character offset on the line.",
			},
			"new_name": map[string]any{
				"type":        "string",
				"description": "New identifier name for the symbol.",
			},
			"apply": map[string]any{
				"type":        "boolean",
				"description": "If true, atomically apply the workspace edits to files inside the workspace. Defaults to false (preview only).",
			},
		},
		"required": []string{"file", "line", "character", "new_name"},
	}
}

type renameInput struct {
	File      string `json:"file"`
	Line      int    `json:"line"`
	Character int    `json:"character"`
	NewName   string `json:"new_name"`
	Apply     bool   `json:"apply"`
}

func (t *RenameTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	if t.manager == nil {
		return "LSP unavailable: language server manager is not configured.", nil
	}

	var input renameInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}
	if input.Line < 1 || input.Character < 1 {
		return "", errors.New("line and character must be 1-based positive integers")
	}
	if strings.TrimSpace(input.NewName) == "" {
		return "", errors.New("new_name cannot be empty")
	}

	absWorkspace, err := canonicalWorkspaceRoot(t.workspace)
	if err != nil {
		return "", err
	}
	absFile, _, err := resolveWorkspacePath(absWorkspace, input.File)
	if err != nil {
		return "", err
	}

	wsEdit, err := t.manager.Rename(ctx, absWorkspace, absFile, input.Line-1, input.Character-1, input.NewName)
	if err != nil {
		if msg, ok := unavailableMessage(err); ok {
			return msg, nil
		}
		return "", err
	}

	type structuredEdit struct {
		StartLine int    `json:"start_line"`
		StartChar int    `json:"start_character"`
		EndLine   int    `json:"end_line"`
		EndChar   int    `json:"end_character"`
		NewText   string `json:"new_text"`
	}
	type fileEditGroup struct {
		File  string           `json:"file"`
		Edits []structuredEdit `json:"edits"`
	}

	var groups []fileEditGroup
	rawByURI := make(map[string][]TextEdit)
	addURI := func(rawURI string, edits []TextEdit) {
		if len(edits) == 0 {
			return
		}
		targetPath, err := URIToFilePath(rawURI)
		if err != nil {
			targetPath = rawURI
		}
		displayPath := displayWorkspacePath(absWorkspace, targetPath)
		rawByURI[rawURI] = append(rawByURI[rawURI], edits...)
		outEdits := make([]structuredEdit, len(edits))
		for i, e := range edits {
			outEdits[i] = structuredEdit{
				StartLine: e.Range.Start.Line + 1,
				StartChar: e.Range.Start.Character + 1,
				EndLine:   e.Range.End.Line + 1,
				EndChar:   e.Range.End.Character + 1,
				NewText:   e.NewText,
			}
		}
		groups = append(groups, fileEditGroup{File: displayPath, Edits: outEdits})
	}

	if wsEdit != nil {
		for uri, edits := range wsEdit.Changes {
			addURI(uri, edits)
		}
		for _, dc := range wsEdit.DocumentChanges {
			addURI(dc.TextDocument.URI, dc.Edits)
		}
	}

	if len(groups) == 0 {
		return fmt.Sprintf("No rename edits returned for %s:%d:%d.", input.File, input.Line, input.Character), nil
	}

	if input.Apply {
		modified, err := applyWorkspaceEdits(absWorkspace, rawByURI)
		if err != nil {
			return "", err
		}
		out := struct {
			Applied       bool            `json:"applied"`
			NewName       string          `json:"new_name"`
			FilesModified []string        `json:"files_modified"`
			Files         []fileEditGroup `json:"files"`
		}{
			Applied:       true,
			NewName:       input.NewName,
			FilesModified: modified,
			Files:         groups,
		}
		b, err := json.MarshalIndent(out, "", "  ")
		if err != nil {
			return "", err
		}
		return string(b), nil
	}

	out := struct {
		Applied bool            `json:"applied"`
		NewName string          `json:"new_name"`
		Files   []fileEditGroup `json:"files"`
	}{
		Applied: false,
		NewName: input.NewName,
		Files:   groups,
	}
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		return "", err
	}
	return string(b), nil
}

// applyWorkspaceEdits atomically applies LSP TextEdits confined to absWorkspace via os.OpenRoot.
func applyWorkspaceEdits(absWorkspace string, editsByURI map[string][]TextEdit) ([]string, error) {
	type plannedWrite struct {
		relPath string
		mode    os.FileMode
		content []byte
	}

	root, err := os.OpenRoot(absWorkspace)
	if err != nil {
		return nil, fmt.Errorf("open workspace root: %w", err)
	}
	defer func() { _ = root.Close() }()

	// Validate all paths and compute updated contents before modifying any file.
	plans := make([]plannedWrite, 0, len(editsByURI))
	uris := make([]string, 0, len(editsByURI))
	for uri := range editsByURI {
		uris = append(uris, uri)
	}
	sort.Strings(uris)

	for _, rawURI := range uris {
		edits := editsByURI[rawURI]
		if len(edits) == 0 {
			continue
		}
		targetPath, err := URIToFilePath(rawURI)
		if err != nil {
			return nil, fmt.Errorf("invalid edit URI %q: %w", rawURI, err)
		}
		_, relPath, err := resolveWorkspacePath(absWorkspace, targetPath)
		if err != nil {
			return nil, err
		}
		f, err := root.Open(relPath)
		if err != nil {
			return nil, fmt.Errorf("open %s: %w", relPath, err)
		}
		info, statErr := f.Stat()
		data, readErr := io.ReadAll(f)
		_ = f.Close()
		if statErr != nil {
			return nil, fmt.Errorf("stat %s: %w", relPath, statErr)
		}
		if readErr != nil {
			return nil, fmt.Errorf("read %s: %w", relPath, readErr)
		}
		updated, err := applyTextEdits(string(data), edits)
		if err != nil {
			return nil, fmt.Errorf("apply edits to %s: %w", relPath, err)
		}
		mode := info.Mode().Perm()
		if mode == 0 {
			mode = 0o644
		}
		plans = append(plans, plannedWrite{
			relPath: relPath,
			mode:    mode,
			content: []byte(updated),
		})
	}

	modified := make([]string, 0, len(plans))
	for _, p := range plans {
		dir := filepath.Dir(p.relPath)
		base := filepath.Base(p.relPath)
		tmpName := fmt.Sprintf(".%s.buddy-rename-%d.tmp", base, os.Getpid())
		tmpRel := tmpName
		if dir != "." && dir != "" {
			tmpRel = filepath.Join(dir, tmpName)
		}
		tf, err := root.OpenFile(tmpRel, os.O_CREATE|os.O_WRONLY|os.O_TRUNC, p.mode)
		if err != nil {
			return modified, fmt.Errorf("create temp file for %s: %w", p.relPath, err)
		}
		if _, err := tf.Write(p.content); err != nil {
			_ = tf.Close()
			_ = root.Remove(tmpRel)
			return modified, fmt.Errorf("write temp file for %s: %w", p.relPath, err)
		}
		if err := tf.Sync(); err != nil {
			_ = tf.Close()
			_ = root.Remove(tmpRel)
			return modified, fmt.Errorf("sync temp file for %s: %w", p.relPath, err)
		}
		if err := tf.Close(); err != nil {
			_ = root.Remove(tmpRel)
			return modified, fmt.Errorf("close temp file for %s: %w", p.relPath, err)
		}
		if err := root.Rename(tmpRel, p.relPath); err != nil {
			_ = root.Remove(tmpRel)
			return modified, fmt.Errorf("atomic rename for %s: %w", p.relPath, err)
		}
		modified = append(modified, filepath.ToSlash(p.relPath))
	}
	return modified, nil
}

func applyTextEdits(content string, edits []TextEdit) (string, error) {
	// Precompute line start byte offsets (handling both \n and \r\n).
	lineStarts := []int{0}
	for i := 0; i < len(content); i++ {
		if content[i] == '\n' {
			lineStarts = append(lineStarts, i+1)
		}
	}
	posToOffset := func(pos Position) (int, error) {
		if pos.Line < 0 || pos.Line >= len(lineStarts) {
			if pos.Line == len(lineStarts) && pos.Character == 0 {
				return len(content), nil
			}
			return 0, fmt.Errorf("position line %d out of range (0..%d)", pos.Line, len(lineStarts)-1)
		}
		start := lineStarts[pos.Line]
		end := len(content)
		if pos.Line+1 < len(lineStarts) {
			end = lineStarts[pos.Line+1]
		}
		line := content[start:end]
		if pos.Character < 0 {
			return 0, fmt.Errorf("position character %d out of range", pos.Character)
		}
		if pos.Character > len(line) {
			return 0, fmt.Errorf("position %d:%d out of line bounds (%d)", pos.Line, pos.Character, len(line))
		}
		return start + pos.Character, nil
	}

	type byteEdit struct {
		start   int
		end     int
		newText string
	}
	resolved := make([]byteEdit, len(edits))
	for i, e := range edits {
		s, err := posToOffset(e.Range.Start)
		if err != nil {
			return "", err
		}
		en, err := posToOffset(e.Range.End)
		if err != nil {
			return "", err
		}
		if en < s {
			return "", fmt.Errorf("edit range inverted: %d..%d", s, en)
		}
		resolved[i] = byteEdit{start: s, end: en, newText: e.NewText}
	}

	sort.Slice(resolved, func(i, j int) bool {
		if resolved[i].start != resolved[j].start {
			return resolved[i].start > resolved[j].start
		}
		return resolved[i].end > resolved[j].end
	})

	out := content
	for i := 0; i < len(resolved); i++ {
		e := resolved[i]
		if i > 0 && e.end > resolved[i-1].start {
			return "", fmt.Errorf("overlapping text edits detected")
		}
		out = out[:e.start] + e.newText + out[e.end:]
	}
	return out, nil
}

// CodeActionsTool lists available code actions (fixes, refactors) via textDocument/codeAction.
type CodeActionsTool struct {
	manager   *Manager
	workspace string
}

// NewCodeActionsTool creates a new lsp_code_actions tool bound to workspace.
func NewCodeActionsTool(manager *Manager, workspace string) *CodeActionsTool {
	return &CodeActionsTool{manager: manager, workspace: workspace}
}

func (t *CodeActionsTool) Name() string { return "lsp_code_actions" }

func (t *CodeActionsTool) Description() string {
	return "List available quick fixes, refactors, and code actions from the language server at a given file range."
}

func (t *CodeActionsTool) ReadOnly() bool          { return true }
func (t *CodeActionsTool) WorkspaceConfined() bool { return true }

func (t *CodeActionsTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"file": map[string]any{
				"type":        "string",
				"description": "Path to the file, relative to the workspace.",
			},
			"line": map[string]any{
				"type":        "integer",
				"description": "1-based start line number.",
			},
			"character": map[string]any{
				"type":        "integer",
				"description": "1-based start column/character offset.",
			},
			"end_line": map[string]any{
				"type":        "integer",
				"description": "Optional 1-based end line number (defaults to line).",
			},
			"end_character": map[string]any{
				"type":        "integer",
				"description": "Optional 1-based end column/character offset (defaults to character).",
			},
		},
		"required": []string{"file", "line", "character"},
	}
}

type codeActionsInput struct {
	File         string `json:"file"`
	Line         int    `json:"line"`
	Character    int    `json:"character"`
	EndLine      int    `json:"end_line"`
	EndCharacter int    `json:"end_character"`
}

func (t *CodeActionsTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	if t.manager == nil {
		return "LSP unavailable: language server manager is not configured.", nil
	}

	var input codeActionsInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}
	if input.Line < 1 || input.Character < 1 {
		return "", errors.New("line and character must be 1-based positive integers")
	}
	endLine := input.EndLine
	if endLine <= 0 {
		endLine = input.Line
	}
	endChar := input.EndCharacter
	if endChar <= 0 {
		endChar = input.Character
	}

	absWorkspace, err := canonicalWorkspaceRoot(t.workspace)
	if err != nil {
		return "", err
	}
	absFile, _, err := resolveWorkspacePath(absWorkspace, input.File)
	if err != nil {
		return "", err
	}

	rng := Range{
		Start: Position{Line: input.Line - 1, Character: input.Character - 1},
		End:   Position{Line: endLine - 1, Character: endChar - 1},
	}
	actions, err := t.manager.CodeActions(ctx, absWorkspace, absFile, rng)
	if err != nil {
		if msg, ok := unavailableMessage(err); ok {
			return msg, nil
		}
		return "", err
	}

	if len(actions) == 0 {
		return fmt.Sprintf("No code actions available at %s:%d:%d.", input.File, input.Line, input.Character), nil
	}

	var sb strings.Builder
	for i, a := range actions {
		pref := ""
		if a.IsPreferred {
			pref = " (preferred)"
		}
		kind := a.Kind
		if kind == "" {
			kind = "action"
		}
		fmt.Fprintf(&sb, "%d. [%s] %s%s", i+1, kind, singleLine(a.Title), pref)
		if a.Command != nil && a.Command.Command != "" {
			fmt.Fprintf(&sb, " (command: %s)", a.Command.Command)
		}
		if a.Edit != nil {
			nFiles := len(a.Edit.Changes) + len(a.Edit.DocumentChanges)
			if nFiles > 0 {
				fmt.Fprintf(&sb, " (edits %d file(s))", nFiles)
			}
		}
		sb.WriteByte('\n')
	}
	return strings.TrimRight(sb.String(), "\n"), nil
}

// WorkspaceDiagnosticsTool aggregates cached diagnostics across all active workspace language servers.
type WorkspaceDiagnosticsTool struct {
	manager   *Manager
	workspace string
}

// NewWorkspaceDiagnosticsTool creates a new lsp_workspace_diagnostics tool bound to workspace.
func NewWorkspaceDiagnosticsTool(manager *Manager, workspace string) *WorkspaceDiagnosticsTool {
	return &WorkspaceDiagnosticsTool{manager: manager, workspace: workspace}
}

func (t *WorkspaceDiagnosticsTool) Name() string { return "lsp_workspace_diagnostics" }

func (t *WorkspaceDiagnosticsTool) Description() string {
	return "Aggregate cached compiler/typechecker diagnostics across all active language servers in the workspace."
}

func (t *WorkspaceDiagnosticsTool) ReadOnly() bool          { return true }
func (t *WorkspaceDiagnosticsTool) WorkspaceConfined() bool { return true }

func (t *WorkspaceDiagnosticsTool) Parameters() any {
	return map[string]any{
		"type":       "object",
		"properties": map[string]any{},
	}
}

func (t *WorkspaceDiagnosticsTool) Execute(ctx context.Context, _ json.RawMessage) (string, error) {
	if t.manager == nil {
		return "LSP unavailable: language server manager is not configured.", nil
	}

	absWorkspace, err := canonicalWorkspaceRoot(t.workspace)
	if err != nil {
		return "", err
	}

	results, err := t.manager.Diagnostics(ctx, absWorkspace, "")
	if err != nil {
		if msg, ok := unavailableMessage(err); ok {
			return msg, nil
		}
		return "", err
	}

	var sb strings.Builder
	total := 0
	for _, fd := range results {
		displayPath := displayWorkspacePath(absWorkspace, fd.Path)
		for _, d := range fd.Diagnostics {
			total++
			line := d.Range.Start.Line + 1
			col := d.Range.Start.Character + 1
			sev := d.Severity.String()
			if d.Source != "" {
				fmt.Fprintf(&sb, "%s:%d:%d [%s] (%s) %s\n", displayPath, line, col, sev, d.Source, singleLine(d.Message))
			} else {
				fmt.Fprintf(&sb, "%s:%d:%d [%s] %s\n", displayPath, line, col, sev, singleLine(d.Message))
			}
		}
	}

	if total == 0 {
		return "No cached workspace diagnostics reported.", nil
	}
	return strings.TrimRight(sb.String(), "\n"), nil
}
