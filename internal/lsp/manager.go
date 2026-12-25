package lsp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"sync/atomic"
	"time"
)

var (
	// ErrServerUnavailable indicates that the language server binary is not installed or not on PATH.
	ErrServerUnavailable = errors.New("lsp server unavailable")
	// ErrUnsupportedLanguage indicates that no language server is configured for the file's extension.
	ErrUnsupportedLanguage = errors.New("unsupported language for lsp")
	// ErrManagerClosed indicates that the Manager has been shut down.
	ErrManagerClosed = errors.New("lsp manager closed")
)

const (
	defaultIdleTimeout    = 10 * time.Minute
	defaultInitTimeout    = 15 * time.Second
	defaultRequestTimeout = 15 * time.Second
	defaultDiagnosticWait = 250 * time.Millisecond
)

// ServerConfig describes how to launch a language server for a language group.
type ServerConfig struct {
	LanguageID string
	Command    string
	Args       []string
	Extensions []string
}

// DefaultServerConfigs returns the built-in language server configurations.
func DefaultServerConfigs() map[string]ServerConfig {
	return map[string]ServerConfig{
		"go": {
			LanguageID: "go",
			Command:    "gopls",
			Extensions: []string{".go"},
		},
		"typescript": {
			LanguageID: "typescript",
			Command:    "typescript-language-server",
			Args:       []string{"--stdio"},
			Extensions: []string{".ts", ".tsx", ".js", ".jsx"},
		},
		"python": {
			LanguageID: "python",
			Command:    "pyright-langserver",
			Args:       []string{"--stdio"},
			Extensions: []string{".py"},
		},
		"rust": {
			LanguageID: "rust",
			Command:    "rust-analyzer",
			Extensions: []string{".rs"},
		},
		"cpp": {
			LanguageID: "cpp",
			Command:    "clangd",
			Extensions: []string{".c", ".h", ".cc", ".cpp", ".cxx", ".hpp", ".hxx"},
		},
	}
}

// ClientStarter creates a connected LSP Client for a given server configuration and workspace root.
type ClientStarter func(ctx context.Context, cfg ServerConfig, workspaceRoot string, handler NotificationHandler) (*Client, error)

// ManagerConfig configures a daemon-shareable LSP Manager.
type ManagerConfig struct {
	// Servers overrides or extends the default language server map keyed by server ID.
	// If nil, DefaultServerConfigs() is used.
	Servers map[string]ServerConfig
	// IdleTimeout shuts down warm language servers after this duration of inactivity.
	// Set to a negative value to disable idle reaping. Zero defaults to 10 minutes.
	IdleTimeout time.Duration
	// IdleCheckInterval controls how often the idle reaper checks servers.
	// Zero defaults to min(IdleTimeout/2, 1m).
	IdleCheckInterval time.Duration
	// InitTimeout bounds the initialize handshake. Zero defaults to 15s.
	InitTimeout time.Duration
	// RequestTimeout bounds individual LSP requests if the caller's context has no deadline.
	// Zero defaults to 15s.
	RequestTimeout time.Duration
	// DiagnosticWait bounds how long Diagnostics waits for publishDiagnostics after didOpen/didChange.
	// Zero defaults to 250ms.
	DiagnosticWait time.Duration
	// LookPath resolves server binaries on PATH. Defaults to exec.LookPath.
	LookPath func(file string) (string, error)
	// StartClient optionally overrides process launching (useful for tests).
	StartClient ClientStarter
}

type serverKey struct {
	workspaceRoot string
	serverID      string
}

type docState struct {
	version    int
	hash       [32]byte
	languageID string
}

type serverInstance struct {
	key    serverKey
	cfg    ServerConfig
	client *Client

	lastUsedUnix atomic.Int64

	docMu sync.Mutex
	docs  map[string]*docState

	diagMu      sync.Mutex
	diagnostics map[string][]Diagnostic
	diagSeq     map[string]uint64
	diagWaiters map[string]chan struct{}
}

func newServerInstance(key serverKey, cfg ServerConfig, client *Client) *serverInstance {
	inst := &serverInstance{
		key:         key,
		cfg:         cfg,
		client:      client,
		docs:        make(map[string]*docState),
		diagnostics: make(map[string][]Diagnostic),
		diagSeq:     make(map[string]uint64),
		diagWaiters: make(map[string]chan struct{}),
	}
	inst.touch()
	return inst
}

func (s *serverInstance) touch() {
	s.lastUsedUnix.Store(time.Now().UnixNano())
}

func (s *serverInstance) lastUsed() time.Time {
	return time.Unix(0, s.lastUsedUnix.Load())
}

func (s *serverInstance) handleNotification(method string, params json.RawMessage) {
	if method != "textDocument/publishDiagnostics" {
		return
	}
	var p PublishDiagnosticsParams
	if err := json.Unmarshal(params, &p); err != nil {
		return
	}
	if p.URI == "" {
		return
	}
	copied := make([]Diagnostic, len(p.Diagnostics))
	copy(copied, p.Diagnostics)

	s.diagMu.Lock()
	s.diagnostics[p.URI] = copied
	s.diagSeq[p.URI]++
	if ch, ok := s.diagWaiters[p.URI]; ok {
		close(ch)
		delete(s.diagWaiters, p.URI)
	}
	s.diagMu.Unlock()
}

func (s *serverInstance) diagSequence(uri string) uint64 {
	s.diagMu.Lock()
	defer s.diagMu.Unlock()
	return s.diagSeq[uri]
}

func (s *serverInstance) waitDiagnosticsAfter(ctx context.Context, uri string, prevSeq uint64, timeout time.Duration) {
	if timeout <= 0 {
		return
	}
	s.diagMu.Lock()
	if s.diagSeq[uri] > prevSeq {
		s.diagMu.Unlock()
		return
	}
	ch, ok := s.diagWaiters[uri]
	if !ok {
		ch = make(chan struct{})
		s.diagWaiters[uri] = ch
	}
	s.diagMu.Unlock()

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case <-ch:
	case <-timer.C:
	case <-ctx.Done():
	case <-s.client.Done():
	}
}

func (s *serverInstance) getDiagnosticsForURI(uri string) []Diagnostic {
	s.diagMu.Lock()
	defer s.diagMu.Unlock()
	list := s.diagnostics[uri]
	out := make([]Diagnostic, len(list))
	copy(out, list)
	return out
}

func (s *serverInstance) allDiagnostics() map[string][]Diagnostic {
	s.diagMu.Lock()
	defer s.diagMu.Unlock()
	out := make(map[string][]Diagnostic, len(s.diagnostics))
	for uri, list := range s.diagnostics {
		if len(list) == 0 {
			continue
		}
		cp := make([]Diagnostic, len(list))
		copy(cp, list)
		out[uri] = cp
	}
	return out
}

type startCall struct {
	done chan struct{}
	inst *serverInstance
	err  error
}

// Manager lazily starts, shares, and cleans up warm LSP servers keyed by (workspaceRoot, languageID).
// It is safe for concurrent use across all conversations and subagents attached to a daemon.
type Manager struct {
	servers           map[string]ServerConfig
	extToServer       map[string]string
	idleTimeout       time.Duration
	idleCheckInterval time.Duration
	initTimeout       time.Duration
	requestTimeout    time.Duration
	diagnosticWait    time.Duration
	lookPath          func(string) (string, error)
	startClient       ClientStarter

	mu       sync.Mutex
	active   map[serverKey]*serverInstance
	starting map[serverKey]*startCall
	closed   bool

	reaperStop chan struct{}
	reaperDone chan struct{}
}

// NewManager constructs a new daemon-shareable LSP Manager.
func NewManager(cfg ManagerConfig) *Manager {
	servers := cfg.Servers
	if servers == nil {
		servers = DefaultServerConfigs()
	} else {
		copied := make(map[string]ServerConfig, len(servers))
		for k, v := range servers {
			copied[k] = v
		}
		servers = copied
	}

	extToServer := make(map[string]string)
	for serverID, sc := range servers {
		for _, ext := range sc.Extensions {
			extToServer[strings.ToLower(ext)] = serverID
		}
	}

	idleTimeout := cfg.IdleTimeout
	if idleTimeout == 0 {
		idleTimeout = defaultIdleTimeout
	}
	idleCheck := cfg.IdleCheckInterval
	if idleTimeout > 0 && idleCheck <= 0 {
		idleCheck = idleTimeout / 2
		if idleCheck > time.Minute {
			idleCheck = time.Minute
		}
		if idleCheck < 50*time.Millisecond {
			idleCheck = 50 * time.Millisecond
		}
	}

	initTimeout := cfg.InitTimeout
	if initTimeout <= 0 {
		initTimeout = defaultInitTimeout
	}
	reqTimeout := cfg.RequestTimeout
	if reqTimeout <= 0 {
		reqTimeout = defaultRequestTimeout
	}
	diagWait := cfg.DiagnosticWait
	if diagWait <= 0 {
		diagWait = defaultDiagnosticWait
	}
	lookPath := cfg.LookPath
	if lookPath == nil {
		lookPath = exec.LookPath
	}

	m := &Manager{
		servers:           servers,
		extToServer:       extToServer,
		idleTimeout:       idleTimeout,
		idleCheckInterval: idleCheck,
		initTimeout:       initTimeout,
		requestTimeout:    reqTimeout,
		diagnosticWait:    diagWait,
		lookPath:          lookPath,
		startClient:       cfg.StartClient,
		active:            make(map[serverKey]*serverInstance),
		starting:          make(map[serverKey]*startCall),
		reaperStop:        make(chan struct{}),
		reaperDone:        make(chan struct{}),
	}

	if m.idleTimeout > 0 {
		go m.reapIdleLoop()
	} else {
		close(m.reaperDone)
	}

	return m
}

// LanguageForFile returns the server group ID and LSP languageId for a file path.
func (m *Manager) LanguageForFile(filePath string) (serverID string, languageID string, ok bool) {
	ext := strings.ToLower(filepath.Ext(filePath))
	if ext == "" {
		return "", "", false
	}
	serverID, ok = m.extToServer[ext]
	if !ok {
		return "", "", false
	}
	switch ext {
	case ".ts":
		languageID = "typescript"
	case ".tsx":
		languageID = "typescriptreact"
	case ".js":
		languageID = "javascript"
	case ".jsx":
		languageID = "javascriptreact"
	case ".c":
		languageID = "c"
	default:
		if sc, exists := m.servers[serverID]; exists && sc.LanguageID != "" {
			languageID = sc.LanguageID
		} else {
			languageID = serverID
		}
	}
	return serverID, languageID, true
}

// ActiveServers returns the number of currently active language server instances.
func (m *Manager) ActiveServers() int {
	m.mu.Lock()
	defer m.mu.Unlock()
	count := 0
	for _, inst := range m.active {
		if inst.client.Alive() {
			count++
		}
	}
	return count
}

// Diagnostics returns diagnostics for a single file (when filePath != "") or all cached
// workspace diagnostics across active language servers for workspaceRoot (when filePath == "").
func (m *Manager) Diagnostics(ctx context.Context, workspaceRoot, filePath string) ([]FileDiagnostics, error) {
	root, err := canonicalWorkspaceRoot(workspaceRoot)
	if err != nil {
		return nil, err
	}

	if strings.TrimSpace(filePath) == "" {
		return m.workspaceDiagnostics(root), nil
	}

	inst, uri, seqBefore, changed, err := m.syncDocument(ctx, root, filePath)
	if err != nil {
		return nil, err
	}

	if changed {
		inst.waitDiagnosticsAfter(ctx, uri, seqBefore, m.diagnosticWait)
	}

	diags := inst.getDiagnosticsForURI(uri)
	return []FileDiagnostics{
		{
			Path:        filePath,
			URI:         uri,
			Diagnostics: diags,
		},
	}, nil
}

func (m *Manager) workspaceDiagnostics(root string) []FileDiagnostics {
	m.mu.Lock()
	var instances []*serverInstance
	for key, inst := range m.active {
		if key.workspaceRoot == root && inst.client.Alive() {
			instances = append(instances, inst)
		}
	}
	m.mu.Unlock()

	byURI := make(map[string][]Diagnostic)
	for _, inst := range instances {
		inst.touch()
		for uri, diags := range inst.allDiagnostics() {
			byURI[uri] = append(byURI[uri], diags...)
		}
	}

	res := make([]FileDiagnostics, 0, len(byURI))
	for uri, diags := range byURI {
		path, err := URIToFilePath(uri)
		if err != nil {
			path = uri
		}
		res = append(res, FileDiagnostics{
			Path:        path,
			URI:         uri,
			Diagnostics: diags,
		})
	}
	sort.Slice(res, func(i, j int) bool {
		return res[i].Path < res[j].Path
	})
	return res
}

// Definition resolves go-to-definition locations for a 0-based (line, character) position.
func (m *Manager) Definition(ctx context.Context, workspaceRoot, filePath string, line, character int) ([]Location, error) {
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

	params := TextDocumentPositionParams{
		TextDocument: TextDocumentIdentifier{URI: uri},
		Position:     Position{Line: line, Character: character},
	}

	var raw json.RawMessage
	if err := inst.client.Call(reqCtx, "textDocument/definition", params, &raw); err != nil {
		m.evictIfDead(inst)
		return nil, fmt.Errorf("textDocument/definition: %w", err)
	}
	inst.touch()
	return parseDefinitionResult(raw)
}

// References finds references to the symbol at a 0-based (line, character) position.
func (m *Manager) References(ctx context.Context, workspaceRoot, filePath string, line, character int, includeDecl bool) ([]Location, error) {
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

	params := ReferenceParams{
		TextDocument: TextDocumentIdentifier{URI: uri},
		Position:     Position{Line: line, Character: character},
		Context:      ReferenceContext{IncludeDeclaration: includeDecl},
	}

	var locs []Location
	if err := inst.client.Call(reqCtx, "textDocument/references", params, &locs); err != nil {
		m.evictIfDead(inst)
		return nil, fmt.Errorf("textDocument/references: %w", err)
	}
	inst.touch()
	return locs, nil
}

// Hover returns the type/documentation hover text at a 0-based (line, character) position.
func (m *Manager) Hover(ctx context.Context, workspaceRoot, filePath string, line, character int) (string, error) {
	root, err := canonicalWorkspaceRoot(workspaceRoot)
	if err != nil {
		return "", err
	}
	inst, uri, _, _, err := m.syncDocument(ctx, root, filePath)
	if err != nil {
		return "", err
	}

	reqCtx, cancel := m.withRequestTimeout(ctx)
	defer cancel()

	params := TextDocumentPositionParams{
		TextDocument: TextDocumentIdentifier{URI: uri},
		Position:     Position{Line: line, Character: character},
	}

	var hover Hover
	if err := inst.client.Call(reqCtx, "textDocument/hover", params, &hover); err != nil {
		m.evictIfDead(inst)
		return "", fmt.Errorf("textDocument/hover: %w", err)
	}
	inst.touch()
	return ExtractHoverText(hover.Contents), nil
}

// ShutdownWorkspace stops all active language servers associated with a workspace root.
func (m *Manager) ShutdownWorkspace(ctx context.Context, workspaceRoot string) error {
	root, err := canonicalWorkspaceRoot(workspaceRoot)
	if err != nil {
		return err
	}
	m.mu.Lock()
	var toStop []*serverInstance
	for key, inst := range m.active {
		if key.workspaceRoot == root {
			toStop = append(toStop, inst)
			delete(m.active, key)
		}
	}
	m.mu.Unlock()

	var firstErr error
	for _, inst := range toStop {
		if err := inst.client.Shutdown(ctx); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

// Shutdown stops the idle reaper and gracefully shuts down all active language servers.
func (m *Manager) Shutdown(ctx context.Context) error {
	m.mu.Lock()
	if m.closed {
		m.mu.Unlock()
		return nil
	}
	m.closed = true
	toStop := make([]*serverInstance, 0, len(m.active))
	for k, inst := range m.active {
		toStop = append(toStop, inst)
		delete(m.active, k)
	}
	m.mu.Unlock()

	close(m.reaperStop)
	<-m.reaperDone

	var firstErr error
	for _, inst := range toStop {
		if err := inst.client.Shutdown(ctx); err != nil && firstErr == nil {
			firstErr = err
		}
	}
	return firstErr
}

func (m *Manager) syncDocument(ctx context.Context, root, filePath string) (*serverInstance, string, uint64, bool, error) {
	serverID, langID, ok := m.LanguageForFile(filePath)
	if !ok {
		return nil, "", 0, false, fmt.Errorf("%w: %s", ErrUnsupportedLanguage, filepath.Ext(filePath))
	}

	inst, err := m.getOrStartServer(ctx, root, serverID)
	if err != nil {
		return nil, "", 0, false, err
	}

	content, err := os.ReadFile(filePath)
	if err != nil {
		return nil, "", 0, false, fmt.Errorf("read file %q: %w", filePath, err)
	}

	uri := FilePathToURI(filePath)
	hash := sha256.Sum256(content)

	inst.docMu.Lock()
	defer inst.docMu.Unlock()

	seqBefore := inst.diagSequence(uri)
	state, opened := inst.docs[uri]
	if !opened {
		err = inst.client.Notify("textDocument/didOpen", DidOpenTextDocumentParams{
			TextDocument: TextDocumentItem{
				URI:        uri,
				LanguageID: langID,
				Version:    1,
				Text:       string(content),
			},
		})
		if err != nil {
			m.evictIfDead(inst)
			return nil, "", 0, false, fmt.Errorf("textDocument/didOpen: %w", err)
		}
		inst.docs[uri] = &docState{
			version:    1,
			hash:       hash,
			languageID: langID,
		}
		inst.touch()
		return inst, uri, seqBefore, true, nil
	}

	if state.hash != hash {
		nextVer := state.version + 1
		err = inst.client.Notify("textDocument/didChange", DidChangeTextDocumentParams{
			TextDocument: VersionedTextDocumentIdentifier{
				URI:     uri,
				Version: nextVer,
			},
			ContentChanges: []TextDocumentContentChangeEvent{
				{Text: string(content)},
			},
		})
		if err != nil {
			m.evictIfDead(inst)
			return nil, "", 0, false, fmt.Errorf("textDocument/didChange: %w", err)
		}
		state.version = nextVer
		state.hash = hash
		inst.touch()
		return inst, uri, seqBefore, true, nil
	}

	inst.touch()
	return inst, uri, seqBefore, false, nil
}

func (m *Manager) getOrStartServer(ctx context.Context, root, serverID string) (*serverInstance, error) {
	key := serverKey{workspaceRoot: root, serverID: serverID}

	for {
		m.mu.Lock()
		if m.closed {
			m.mu.Unlock()
			return nil, ErrManagerClosed
		}

		if inst, ok := m.active[key]; ok {
			if inst.client.Alive() {
				inst.touch()
				m.mu.Unlock()
				return inst, nil
			}
			// Dead server crashed; evict and lazily restart below.
			delete(m.active, key)
		}

		if pending, ok := m.starting[key]; ok {
			m.mu.Unlock()
			select {
			case <-pending.done:
				if pending.err != nil {
					return nil, pending.err
				}
				if pending.inst != nil && pending.inst.client.Alive() {
					return pending.inst, nil
				}
				continue
			case <-ctx.Done():
				return nil, ctx.Err()
			}
		}

		cfg, exists := m.servers[serverID]
		if !exists {
			m.mu.Unlock()
			return nil, fmt.Errorf("%w: %s", ErrUnsupportedLanguage, serverID)
		}

		call := &startCall{done: make(chan struct{})}
		m.starting[key] = call
		m.mu.Unlock()

		inst, err := m.startAndInitialize(ctx, key, cfg)

		m.mu.Lock()
		delete(m.starting, key)
		if err == nil {
			if m.closed {
				m.mu.Unlock()
				_ = inst.client.Shutdown(context.Background())
				call.err = ErrManagerClosed
				close(call.done)
				return nil, ErrManagerClosed
			}
			m.active[key] = inst
			call.inst = inst
		} else {
			call.err = err
		}
		close(call.done)
		m.mu.Unlock()

		return inst, err
	}
}

func (m *Manager) startAndInitialize(ctx context.Context, key serverKey, cfg ServerConfig) (*serverInstance, error) {
	resolvedCmd := cfg.Command
	if m.startClient == nil {
		binPath, err := m.lookPath(cfg.Command)
		if err != nil {
			return nil, fmt.Errorf("%w: %q for %s not found on PATH", ErrServerUnavailable, cfg.Command, key.serverID)
		}
		resolvedCmd = binPath
	}

	// Placeholder instance so notifications delivered immediately during/after initialize are captured.
	inst := newServerInstance(key, cfg, nil)

	var client *Client
	var err error
	if m.startClient != nil {
		client, err = m.startClient(ctx, cfg, key.workspaceRoot, inst.handleNotification)
	} else {
		client, err = StartProcess(ctx, resolvedCmd, cfg.Args, key.workspaceRoot, inst.handleNotification)
	}
	if err != nil {
		return nil, fmt.Errorf("start lsp %s (%s): %w", key.serverID, cfg.Command, err)
	}
	inst.client = client

	initCtx, cancel := context.WithTimeout(ctx, m.initTimeout)
	defer cancel()

	rootURI := FilePathToURI(key.workspaceRoot)
	initParams := InitializeParams{
		ProcessID: os.Getpid(),
		ClientInfo: &ClientInfo{
			Name:    "buddy-agent",
			Version: "1.0",
		},
		RootURI:  rootURI,
		RootPath: key.workspaceRoot,
		WorkspaceFolders: []WorkspaceFolder{
			{
				URI:  rootURI,
				Name: filepath.Base(key.workspaceRoot),
			},
		},
		Capabilities: map[string]any{
			"textDocument": map[string]any{
				"synchronization": map[string]any{
					"didSave": false,
				},
				"hover": map[string]any{
					"contentFormat": []string{"markdown", "plaintext"},
				},
				"definition": map[string]any{
					"linkSupport": true,
				},
				"references": map[string]any{},
				"publishDiagnostics": map[string]any{
					"relatedInformation": false,
				},
			},
			"workspace": map[string]any{
				"workspaceFolders": true,
			},
		},
	}

	var initRes InitializeResult
	if err := client.Call(initCtx, "initialize", initParams, &initRes); err != nil {
		stderr := strings.TrimSpace(client.Stderr())
		_ = client.Shutdown(context.Background())
		if stderr != "" {
			return nil, fmt.Errorf("initialize lsp %s: %w (stderr: %s)", key.serverID, err, stderr)
		}
		return nil, fmt.Errorf("initialize lsp %s: %w", key.serverID, err)
	}

	if err := client.Notify("initialized", map[string]any{}); err != nil {
		_ = client.Shutdown(context.Background())
		return nil, fmt.Errorf("initialized notification %s: %w", key.serverID, err)
	}

	inst.touch()
	return inst, nil
}

func (m *Manager) evictIfDead(inst *serverInstance) {
	if inst == nil || inst.client.Alive() {
		return
	}
	m.mu.Lock()
	if cur, ok := m.active[inst.key]; ok && cur == inst {
		delete(m.active, inst.key)
	}
	m.mu.Unlock()
}

func (m *Manager) withRequestTimeout(ctx context.Context) (context.Context, context.CancelFunc) {
	if _, hasDeadline := ctx.Deadline(); hasDeadline {
		return ctx, func() {}
	}
	return context.WithTimeout(ctx, m.requestTimeout)
}

func (m *Manager) reapIdleLoop() {
	defer close(m.reaperDone)
	ticker := time.NewTicker(m.idleCheckInterval)
	defer ticker.Stop()

	for {
		select {
		case <-m.reaperStop:
			return
		case <-ticker.C:
			m.reapOnce()
		}
	}
}

func (m *Manager) reapOnce() {
	cutoff := time.Now().Add(-m.idleTimeout)
	var expired []*serverInstance

	m.mu.Lock()
	for key, inst := range m.active {
		if !inst.client.Alive() || inst.lastUsed().Before(cutoff) {
			expired = append(expired, inst)
			delete(m.active, key)
		}
	}
	m.mu.Unlock()

	for _, inst := range expired {
		_ = inst.client.Shutdown(context.Background())
	}
}

func canonicalWorkspaceRoot(root string) (string, error) {
	if strings.TrimSpace(root) == "" {
		return "", errors.New("workspace root cannot be empty")
	}
	abs, err := filepath.Abs(root)
	if err != nil {
		return "", fmt.Errorf("resolve workspace root: %w", err)
	}
	if resolved, err := filepath.EvalSymlinks(abs); err == nil {
		abs = resolved
	}
	return filepath.Clean(abs), nil
}

func parseDefinitionResult(raw json.RawMessage) ([]Location, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}

	// Single Location object
	if trimmed[0] == '{' {
		var loc Location
		if err := json.Unmarshal(trimmed, &loc); err == nil && loc.URI != "" {
			return []Location{loc}, nil
		}
		var link LocationLink
		if err := json.Unmarshal(trimmed, &link); err == nil && link.TargetURI != "" {
			return []Location{locationLinkToLocation(link)}, nil
		}
		return nil, nil
	}

	// Array of Location or LocationLink
	if trimmed[0] == '[' {
		var items []json.RawMessage
		if err := json.Unmarshal(trimmed, &items); err != nil {
			return nil, fmt.Errorf("unmarshal definition array: %w", err)
		}
		out := make([]Location, 0, len(items))
		for _, item := range items {
			var loc Location
			if err := json.Unmarshal(item, &loc); err == nil && loc.URI != "" {
				out = append(out, loc)
				continue
			}
			var link LocationLink
			if err := json.Unmarshal(item, &link); err == nil && link.TargetURI != "" {
				out = append(out, locationLinkToLocation(link))
			}
		}
		return out, nil
	}

	return nil, nil
}

func locationLinkToLocation(link LocationLink) Location {
	r := link.TargetSelectionRange
	if r.Start == (Position{}) && r.End == (Position{}) {
		r = link.TargetRange
	}
	return Location{
		URI:   link.TargetURI,
		Range: r,
	}
}
