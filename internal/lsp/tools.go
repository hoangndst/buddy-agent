package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/hoangndst/buddy-agent/internal/tools"
)

const (
	defaultReferencesLimit = 50
	maxReferencesLimit     = 200
	definitionContextLines = 2
)

// Compile-time assertions that all 6 LSP tools satisfy internal/tools.Tool.
var (
	_ tools.Tool = (*DiagnosticsTool)(nil)
	_ tools.Tool = (*DefinitionTool)(nil)
	_ tools.Tool = (*ReferencesTool)(nil)
	_ tools.Tool = (*HoverTool)(nil)
	_ tools.Tool = (*DocumentSymbolsTool)(nil)
	_ tools.Tool = (*WorkspaceSymbolsTool)(nil)
)

// NewTools creates all 6 read-only, workspace-confined LSP tools backed by the shared Manager.
func NewTools(manager *Manager, workspace string) []tools.Tool {
	return []tools.Tool{
		NewDiagnosticsTool(manager, workspace),
		NewDefinitionTool(manager, workspace),
		NewReferencesTool(manager, workspace),
		NewHoverTool(manager, workspace),
		NewDocumentSymbolsTool(manager, workspace),
		NewWorkspaceSymbolsTool(manager, workspace),
	}
}

// RegisterTools registers all 6 LSP tools into a Buddy tool registry.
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
