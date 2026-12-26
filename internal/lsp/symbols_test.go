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

func symbolTestJSON(v any) json.RawMessage {
	b, _ := json.Marshal(v)
	return b
}

func startSymbolMockClient(t *testing.T, handler NotificationHandler, docMode string) *Client {
	t.Helper()
	cToSReader, cToSWriter := io.Pipe()
	sToCReader, sToCWriter := io.Pipe()

	client := NewClientFromStreams(sToCReader, cToSWriter, nil, func() error {
		_ = sToCReader.Close()
		_ = cToSWriter.Close()
		return nil
	}, handler)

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
			case "textDocument/documentSymbol":
				if docMode == "flat" {
					syms := []SymbolInformation{
						{
							Name:          "Run",
							Kind:          6,
							ContainerName: "Server",
							Location:      Location{URI: "file:///tmp/main.go", Range: Range{Start: Position{Line: 9, Character: 0}}},
						},
					}
					send(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: symbolTestJSON(syms)})
				} else {
					syms := []DocumentSymbol{
						{
							Name:           "Server",
							Kind:           23,
							SelectionRange: Range{Start: Position{Line: 2, Character: 5}},
							Children: []DocumentSymbol{
								{
									Name:           "Start",
									Kind:           6,
									Detail:         "func() error",
									SelectionRange: Range{Start: Position{Line: 5, Character: 0}},
								},
							},
						},
					}
					send(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: symbolTestJSON(syms)})
				}
			case "workspace/symbol":
				var p WorkspaceSymbolParams
				_ = json.Unmarshal(msg.Params, &p)
				syms := []SymbolInformation{
					{
						Name:          "HandleRequest",
						Kind:          12,
						ContainerName: "httpapi",
						Location:      Location{URI: "file:///tmp/api.go", Range: Range{Start: Position{Line: 14, Character: 0}}},
					},
				}
				if p.Query != "" && !strings.Contains(strings.ToLower(syms[0].Name), strings.ToLower(p.Query)) {
					syms = nil
				}
				send(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: symbolTestJSON(syms)})
			case "shutdown":
				send(rpcMessage{JSONRPC: "2.0", ID: msg.ID, Result: json.RawMessage("null")})
			case "exit":
				return
			}
		}
	}()

	return client
}

func TestLSPSymbolTools(t *testing.T) {
	ws := t.TempDir()
	goFile := filepath.Join(ws, "main.go")
	if err := os.WriteFile(goFile, []byte("package main\nfunc main() {}\n"), 0644); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(ManagerConfig{
		IdleTimeout: -1,
		StartClient: func(_ context.Context, _ ServerConfig, _ string, handler NotificationHandler) (*Client, error) {
			return startSymbolMockClient(t, handler, "hierarchical"), nil
		},
	})
	defer func() { _ = mgr.Shutdown(context.Background()) }()

	reg := tools.NewRegistry(10000)
	RegisterTools(reg, mgr, ws)

	docTool, ok := reg.Get("lsp_document_symbols")
	if !ok {
		t.Fatal("lsp_document_symbols not registered by RegisterTools")
	}
	wsTool, ok := reg.Get("lsp_workspace_symbols")
	if !ok {
		t.Fatal("lsp_workspace_symbols not registered by RegisterTools")
	}
	if !docTool.(interface{ ReadOnly() bool }).ReadOnly() || !docTool.(interface{ WorkspaceConfined() bool }).WorkspaceConfined() {
		t.Fatal("lsp_document_symbols must be ReadOnly and WorkspaceConfined")
	}
	if !wsTool.(interface{ ReadOnly() bool }).ReadOnly() || !wsTool.(interface{ WorkspaceConfined() bool }).WorkspaceConfined() {
		t.Fatal("lsp_workspace_symbols must be ReadOnly and WorkspaceConfined")
	}

	// Before any server is active, workspace symbols reports unavailable cleanly
	unavail, err := wsTool.Execute(context.Background(), json.RawMessage(`{"query":"Handle"}`))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if !strings.Contains(unavail, "LSP unavailable") {
		t.Fatalf("expected LSP unavailable message, got %q", unavail)
	}

	// Document symbols starts the server and formats hierarchical output
	docOut, err := docTool.Execute(context.Background(), json.RawMessage(`{"file":"main.go"}`))
	if err != nil {
		t.Fatalf("document symbols failed: %v", err)
	}
	if !strings.Contains(docOut, "Server [Struct] line 3") || !strings.Contains(docOut, "  - Start [Method] (func() error) line 6") {
		t.Fatalf("unexpected document symbols output:\n%s", docOut)
	}

	// Workspace symbols now queries the active server
	wsOut, err := wsTool.Execute(context.Background(), json.RawMessage(`{"query":"Handle"}`))
	if err != nil {
		t.Fatalf("workspace symbols failed: %v", err)
	}
	if !strings.Contains(wsOut, "httpapi.HandleRequest [Function]") {
		t.Fatalf("unexpected workspace symbols output:\n%s", wsOut)
	}

	// Flat SymbolInformation fallback
	flatMgr := NewManager(ManagerConfig{
		IdleTimeout: -1,
		StartClient: func(_ context.Context, _ ServerConfig, _ string, handler NotificationHandler) (*Client, error) {
			return startSymbolMockClient(t, handler, "flat"), nil
		},
	})
	defer func() { _ = flatMgr.Shutdown(context.Background()) }()
	flatOut, err := NewDocumentSymbolsTool(flatMgr, ws).Execute(context.Background(), json.RawMessage(`{"file":"main.go"}`))
	if err != nil {
		t.Fatalf("flat document symbols failed: %v", err)
	}
	if !strings.Contains(flatOut, "Server.Run [Method] line 10") {
		t.Fatalf("unexpected flat document symbols output:\n%s", flatOut)
	}
}
