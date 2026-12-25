package lsp

import (
	"bufio"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"
	"testing"
)

func TestPostEditDiagnosticsFormatter(t *testing.T) {
	if got := PostEditDiagnosticsFormatter(nil, "/tmp"); got != nil {
		t.Fatal("expected nil formatter when manager is nil")
	}

	ws := t.TempDir()
	mgr := NewManager(ManagerConfig{
		IdleTimeout: -1,
		Servers: map[string]ServerConfig{
			"go": {
				LanguageID: "go",
				Command:    "fake-gopls-not-installed",
				Extensions: []string{".go"},
			},
		},
		LookPath: func(string) (string, error) {
			return "", fmt.Errorf("not found")
		},
	})
	defer func() { _ = mgr.Shutdown(context.Background()) }()

	formatter := PostEditDiagnosticsFormatter(mgr, ws)
	if formatter == nil {
		t.Fatal("expected non-nil formatter")
	}
	if out := formatter(context.Background(), []string{"main.go", "README.md"}); out != "" {
		t.Fatalf("expected empty output when server unavailable/unsupported, got %q", out)
	}
	if out := formatter(context.Background(), nil); out != "" {
		t.Fatalf("expected empty output for empty paths, got %q", out)
	}
}

func TestPostEditDiagnosticsFormatterFiltersAndCaps(t *testing.T) {
	ws := t.TempDir()
	mainPath := ws + "/main.go"
	if err := os.WriteFile(mainPath, []byte("package main\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	mgr := NewManager(ManagerConfig{
		IdleTimeout: -1,
		Servers: map[string]ServerConfig{
			"go": {
				LanguageID: "go",
				Command:    "mock-gopls",
				Extensions: []string{".go"},
			},
		},
		LookPath: func(string) (string, error) {
			return "/usr/bin/true", nil
		},
		StartClient: func(_ context.Context, _ ServerConfig, _ string, handler NotificationHandler) (*Client, error) {
			c2sR, c2sW := io.Pipe()
			s2cR, s2cW := io.Pipe()
			go func() {
				defer func() {
					_ = s2cW.Close()
					_ = c2sR.Close()
				}()
				br := bufio.NewReader(c2sR)
				for {
					body, err := readFrame(br)
					if err != nil {
						return
					}
					var req struct {
						ID     *int64 `json:"id"`
						Method string `json:"method"`
					}
					if err := json.Unmarshal(body, &req); err != nil {
						return
					}
					switch req.Method {
					case "initialize":
						resp, _ := json.Marshal(map[string]any{
							"jsonrpc": "2.0",
							"id":      *req.ID,
							"result":  map[string]any{"capabilities": map[string]any{}},
						})
						_ = writeFrame(s2cW, resp)
					case "textDocument/didOpen":
						diags := make([]Diagnostic, 0, 25)
						diags = append(diags,
							Diagnostic{Severity: SeverityInformation, Message: "info-ignored"},
							Diagnostic{Severity: SeverityHint, Message: "hint-ignored"},
						)
						for i := 0; i < 23; i++ {
							sev := SeverityError
							if i%2 == 1 {
								sev = SeverityWarning
							}
							diags = append(diags, Diagnostic{
								Range:    Range{Start: Position{Line: i, Character: 3}},
								Severity: sev,
								Message:  fmt.Sprintf("diag %d", i),
							})
						}
						notif, _ := json.Marshal(map[string]any{
							"jsonrpc": "2.0",
							"method":  "textDocument/publishDiagnostics",
							"params": PublishDiagnosticsParams{
								URI:         "file://" + mainPath,
								Diagnostics: diags,
							},
						})
						_ = writeFrame(s2cW, notif)
					case "shutdown":
						resp, _ := json.Marshal(map[string]any{
							"jsonrpc": "2.0",
							"id":      *req.ID,
							"result":  nil,
						})
						_ = writeFrame(s2cW, resp)
					}
				}
			}()
			closeFn := func() error {
				_ = c2sW.Close()
				_ = s2cR.Close()
				return nil
			}
			return NewClientFromStreams(s2cR, c2sW, nil, closeFn, handler), nil
		},
	})
	defer func() { _ = mgr.Shutdown(context.Background()) }()

	formatter := PostEditDiagnosticsFormatter(mgr, ws)
	out := formatter(context.Background(), []string{"main.go"})
	if out == "" {
		t.Fatal("expected formatted diagnostics, got empty string")
	}
	if strings.Contains(out, "info-ignored") || strings.Contains(out, "hint-ignored") {
		t.Fatalf("expected info/hint diagnostics to be filtered out, got:\n%s", out)
	}
	if !strings.Contains(out, "main.go:1:4: error: diag 0") {
		t.Fatalf("expected 1-indexed line/col formatting, got:\n%s", out)
	}
	if !strings.Contains(out, "... and 3 more diagnostic(s)") {
		t.Fatalf("expected capping at 20 lines with overflow note, got:\n%s", out)
	}
}
