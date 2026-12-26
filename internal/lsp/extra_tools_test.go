package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"

	"github.com/hoangndst/buddy-agent/internal/tools"
)

func startExtraToolsMockClient(t *testing.T, handler NotificationHandler, ws string) *Client {
	t.Helper()
	cToSReader, cToSWriter := io.Pipe()
	sToCReader, sToCWriter := io.Pipe()

	client := NewClientFromStreams(sToCReader, cToSWriter, nil, func() error {
		_ = sToCReader.Close()
		_ = cToSWriter.Close()
		return nil
	}, handler)

	mainURI := FilePathToURI(filepath.Join(ws, "main.go"))

	go func() {
		defer func() { _ = sToCWriter.Close() }()
		defer func() { _ = cToSReader.Close() }()

		br := bufio.NewReader(cToSReader)
		var writeMu sync.Mutex
		send := func(msg rpcMessage) {
			payload, err := json.Marshal(msg)
			if err != nil {
				return
			}
			writeMu.Lock()
			_ = writeFrame(sToCWriter, payload)
			writeMu.Unlock()
		}

		for {
			body, err := readFrame(br)
			if err != nil {
				return
			}
			var msg rpcMessage
			if err := json.Unmarshal(body, &msg); err != nil {
				continue
			}
			switch msg.Method {
			case "initialize":
				send(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: symbolTestJSON(map[string]any{"capabilities": map[string]any{}})})
			case "textDocument/didOpen":
				// Publish a diagnostic so workspace_diagnostics & codeAction context have data.
				send(rpcMessage{
					JSONRPC: "2.0",
					Method:  "textDocument/publishDiagnostics",
					Params: symbolTestJSON(PublishDiagnosticsParams{
						URI: mainURI,
						Diagnostics: []Diagnostic{
							{
								Range:    Range{Start: Position{Line: 1, Character: 5}, End: Position{Line: 1, Character: 8}},
								Severity: SeverityError,
								Source:   "mock",
								Message:  "undefined: foo",
							},
						},
					}),
				})
			case "textDocument/rename":
				var p RenameParams
				_ = json.Unmarshal(msg.Params, &p)
				edit := WorkspaceEdit{
					Changes: map[string][]TextEdit{
						mainURI: {
							{
								Range:   Range{Start: Position{Line: 1, Character: 5}, End: Position{Line: 1, Character: 8}},
								NewText: p.NewName,
							},
						},
					},
				}
				send(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: symbolTestJSON(edit)})
			case "textDocument/codeAction":
				actions := []CodeAction{
					{
						Title:       "Organize imports",
						Kind:        "source.organizeImports",
						IsPreferred: true,
						Edit: &WorkspaceEdit{
							Changes: map[string][]TextEdit{
								mainURI: {{Range: Range{}, NewText: ""}},
							},
						},
					},
					{
						Title:   "Extract function",
						Kind:    "refactor.extract",
						Command: &Command{Title: "Extract function", Command: "mock.extract"},
					},
				}
				send(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: symbolTestJSON(actions)})
			case "shutdown":
				send(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: json.RawMessage("null")})
			case "exit":
				return
			}
		}
	}()

	return client
}

func TestLSPExtraTools(t *testing.T) {
	ws := t.TempDir()
	goFile := filepath.Join(ws, "main.go")
	if err := os.WriteFile(goFile, []byte("package main\nfunc foo() {}\n"), 0644); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(ManagerConfig{
		IdleTimeout: -1,
		StartClient: func(_ context.Context, _ ServerConfig, workspaceRoot string, handler NotificationHandler) (*Client, error) {
			return startExtraToolsMockClient(t, handler, workspaceRoot), nil
		},
	})
	defer func() { _ = mgr.Shutdown(context.Background()) }()

	reg := tools.NewRegistry(10000)
	RegisterTools(reg, mgr, ws)

	renameTool, ok := reg.Get("lsp_rename")
	if !ok {
		t.Fatal("lsp_rename not registered")
	}
	actionsTool, ok := reg.Get("lsp_code_actions")
	if !ok {
		t.Fatal("lsp_code_actions not registered")
	}
	wsDiagTool, ok := reg.Get("lsp_workspace_diagnostics")
	if !ok {
		t.Fatal("lsp_workspace_diagnostics not registered")
	}

	if renameTool.(interface{ ReadOnly() bool }).ReadOnly() {
		t.Fatal("lsp_rename must not be ReadOnly")
	}
	if !actionsTool.(interface{ ReadOnly() bool }).ReadOnly() || !actionsTool.(interface{ WorkspaceConfined() bool }).WorkspaceConfined() {
		t.Fatal("lsp_code_actions must be ReadOnly and WorkspaceConfined")
	}
	if !wsDiagTool.(interface{ ReadOnly() bool }).ReadOnly() || !wsDiagTool.(interface{ WorkspaceConfined() bool }).WorkspaceConfined() {
		t.Fatal("lsp_workspace_diagnostics must be ReadOnly and WorkspaceConfined")
	}

	// 1. Rename preview (default apply=false leaves file unchanged)
	renOut, err := renameTool.Execute(context.Background(), json.RawMessage(`{"file":"main.go","line":2,"character":6,"new_name":"bar"}`))
	if err != nil {
		t.Fatalf("lsp_rename failed: %v", err)
	}
	if !strings.Contains(renOut, `"new_name": "bar"`) || !strings.Contains(renOut, `"file": "main.go"`) || !strings.Contains(renOut, `"applied": false`) {
		t.Fatalf("unexpected lsp_rename output:\n%s", renOut)
	}
	beforeApply, err := os.ReadFile(goFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(beforeApply), "func foo()") {
		t.Fatalf("expected preview mode to leave file unchanged, got:\n%s", string(beforeApply))
	}

	// 1b. Rename apply=true atomically writes edits inside workspace
	applyOut, err := renameTool.Execute(context.Background(), json.RawMessage(`{"file":"main.go","line":2,"character":6,"new_name":"bar","apply":true}`))
	if err != nil {
		t.Fatalf("lsp_rename apply=true failed: %v", err)
	}
	if !strings.Contains(applyOut, `"applied": true`) || !strings.Contains(applyOut, `"files_modified"`) {
		t.Fatalf("unexpected lsp_rename apply output:\n%s", applyOut)
	}
	afterApply, err := os.ReadFile(goFile)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(afterApply), "func bar()") {
		t.Fatalf("expected apply=true to rename foo->bar, got:\n%s", string(afterApply))
	}

	// 1c. applyWorkspaceEdits rejects paths outside workspace
	outsideURI := FilePathToURI(filepath.Join(t.TempDir(), "escape.go"))
	if _, err := applyWorkspaceEdits(ws, map[string][]TextEdit{
		outsideURI: {{Range: Range{}, NewText: "hacked"}},
	}); err == nil {
		t.Fatal("expected applyWorkspaceEdits to reject path outside workspace")
	}

	// 2. Code actions
	actOut, err := actionsTool.Execute(context.Background(), json.RawMessage(`{"file":"main.go","line":2,"character":6}`))
	if err != nil {
		t.Fatalf("lsp_code_actions failed: %v", err)
	}
	if !strings.Contains(actOut, "Organize imports") || !strings.Contains(actOut, "Extract function") {
		t.Fatalf("unexpected lsp_code_actions output:\n%s", actOut)
	}

	// 3. Workspace diagnostics
	diagOut, err := wsDiagTool.Execute(context.Background(), json.RawMessage(`{}`))
	if err != nil {
		t.Fatalf("lsp_workspace_diagnostics failed: %v", err)
	}
	if !strings.Contains(diagOut, "undefined: foo") || !strings.Contains(diagOut, "main.go:2:6") {
		t.Fatalf("unexpected lsp_workspace_diagnostics output:\n%s", diagOut)
	}
}
