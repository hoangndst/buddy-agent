package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/hoangndst/buddy-agent/internal/agent/provider"
	"github.com/hoangndst/buddy-agent/internal/memory"
	"github.com/hoangndst/buddy-agent/internal/tools"
	"github.com/openai/openai-go"
)

func TestPostEditDiagnosticsHook(t *testing.T) {
	tests := []struct {
		name         string
		setup        func(t *testing.T, dir string)
		toolName     string
		args         map[string]any
		diagOutput   string
		wantCalled   bool
		wantPaths    []string
		wantContains string
		wantAbsent   bool
	}{
		{
			name:     "write_file appends diagnostics",
			toolName: "write_file",
			args: map[string]any{
				"path":    "pkg/hello.go",
				"content": "package pkg\n",
			},
			diagOutput:   "pkg/hello.go:1:1: unused import",
			wantCalled:   true,
			wantPaths:    []string{"pkg/hello.go"},
			wantContains: "\n\n[LSP Diagnostics]\npkg/hello.go:1:1: unused import",
		},
		{
			name: "edit_file appends diagnostics",
			setup: func(t *testing.T, dir string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc main() {}\n"), 0644); err != nil {
					t.Fatal(err)
				}
			},
			toolName: "edit_file",
			args: map[string]any{
				"path":        "main.go",
				"target":      "func main() {}",
				"replacement": "func main() { _ = 1 }",
			},
			diagOutput:   "main.go:2:15: suspicious assignment",
			wantCalled:   true,
			wantPaths:    []string{"main.go"},
			wantContains: "\n\n[LSP Diagnostics]\nmain.go:2:15: suspicious assignment",
		},
		{
			name: "apply_patch appends diagnostics for all unique paths",
			setup: func(t *testing.T, dir string) {
				t.Helper()
				if err := os.WriteFile(filepath.Join(dir, "a.go"), []byte("package a\nvar x = 1\n"), 0644); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(filepath.Join(dir, "b.go"), []byte("package b\nvar y = 2\n"), 0644); err != nil {
					t.Fatal(err)
				}
			},
			toolName: "apply_patch",
			args: map[string]any{
				"files": []map[string]any{
					{
						"path":   "a.go",
						"action": "modify",
						"hunks": []map[string]any{
							{"target": "var x = 1", "replacement": "var x = 10"},
						},
					},
					{
						"path":   "b.go",
						"action": "modify",
						"hunks": []map[string]any{
							{"target": "var y = 2", "replacement": "var y = 20"},
						},
					},
				},
			},
			diagOutput:   "a.go:2:5: warning\nb.go:2:5: warning",
			wantCalled:   true,
			wantPaths:    []string{"a.go", "b.go"},
			wantContains: "\n\n[LSP Diagnostics]\na.go:2:5: warning\nb.go:2:5: warning",
		},
		{
			name:     "skipped on edit_file tool error",
			toolName: "edit_file",
			args: map[string]any{
				"path":        "nonexistent.go",
				"target":      "foo",
				"replacement": "bar",
			},
			diagOutput: "should not appear",
			wantCalled: false,
			wantAbsent: true,
		},
		{
			name:     "skipped on write_file tool error",
			toolName: "write_file",
			args: map[string]any{
				"path":    "../escape.go",
				"content": "bad",
			},
			diagOutput: "should not appear",
			wantCalled: false,
			wantAbsent: true,
		},
		{
			name:     "skipped on apply_patch tool error",
			toolName: "apply_patch",
			args: map[string]any{
				"files": []map[string]any{
					{
						"path":   "missing.go",
						"action": "modify",
						"hunks": []map[string]any{
							{"target": "a", "replacement": "b"},
						},
					},
				},
			},
			diagOutput: "should not appear",
			wantCalled: false,
			wantAbsent: true,
		},
		{
			name:     "empty diagnostics does not append header",
			toolName: "write_file",
			args: map[string]any{
				"path":    "clean.go",
				"content": "package main\n",
			},
			diagOutput: "   \n  ",
			wantCalled: true,
			wantPaths:  []string{"clean.go"},
			wantAbsent: true,
		},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			dir := t.TempDir()
			if tc.setup != nil {
				tc.setup(t, dir)
			}

			reg := tools.NewRegistry(10000)
			reg.Register(tools.NewWriteFileTool(dir))
			reg.Register(tools.NewEditFileTool(dir))
			reg.Register(tools.NewApplyPatchTool(dir))

			rawArgs, err := json.Marshal(tc.args)
			if err != nil {
				t.Fatalf("marshal args: %v", err)
			}

			mockProv := &mockChatClient{
				responses: []*openai.ChatCompletion{
					{
						Choices: []openai.ChatCompletionChoice{
							{
								Message: openai.ChatCompletionMessage{
									Role: "assistant",
									ToolCalls: []openai.ChatCompletionMessageToolCall{
										{
											ID:   "call_1",
											Type: "function",
											Function: openai.ChatCompletionMessageToolCallFunction{
												Name:      tc.toolName,
												Arguments: string(rawArgs),
											},
										},
									},
								},
							},
						},
					},
					{
						Choices: []openai.ChatCompletionChoice{
							{
								Message: openai.ChatCompletionMessage{
									Role:    "assistant",
									Content: "done",
								},
							},
						},
					},
				},
			}

			var (
				mu         sync.Mutex
				called     bool
				gotPaths   []string
				toolResult string
			)

			engine := NewEngine(
				mockProv,
				"test-model",
				5,
				reg,
				memory.NewManager(dir),
				func(ev Event) {
					if ev.Type == EventToolResult && ev.ToolCallID == "call_1" {
						mu.Lock()
						toolResult = ev.ToolResult
						mu.Unlock()
					}
				},
				WithWorkspaceDir(dir),
				WithPostEditDiagnostics(func(ctx context.Context, paths []string) string {
					if _, hasDeadline := ctx.Deadline(); !hasDeadline {
						t.Error("expected post-edit diagnostics context to have a deadline")
					}
					mu.Lock()
					called = true
					gotPaths = append([]string(nil), paths...)
					mu.Unlock()
					return tc.diagOutput
				}),
			)

			out, err := engine.Run(context.Background(), "modify file")
			if err != nil {
				t.Fatalf("engine.Run failed: %v", err)
			}
			if out != "done" {
				t.Fatalf("expected final output 'done', got %q", out)
			}

			mu.Lock()
			defer mu.Unlock()

			if called != tc.wantCalled {
				t.Fatalf("callback called=%v, want %v (result=%q)", called, tc.wantCalled, toolResult)
			}
			if tc.wantCalled && !reflect.DeepEqual(gotPaths, tc.wantPaths) {
				t.Fatalf("got paths %v, want %v", gotPaths, tc.wantPaths)
			}
			if tc.wantContains != "" && !strings.Contains(toolResult, tc.wantContains) {
				t.Fatalf("tool result %q missing expected diagnostics %q", toolResult, tc.wantContains)
			}
			if tc.wantAbsent && strings.Contains(toolResult, "[LSP Diagnostics]") {
				t.Fatalf("tool result %q unexpectedly contained diagnostics header", toolResult)
			}
		})
	}
}

func TestPostEditDiagnosticsTimeout(t *testing.T) {
	dir := t.TempDir()
	reg := tools.NewRegistry(10000)
	reg.Register(tools.NewWriteFileTool(dir))

	rawArgs, _ := json.Marshal(map[string]any{
		"path":    "slow.go",
		"content": "package main\n",
	})

	mockProv := &capturingToolResultProvider{
		responses: []*provider.GenerateResponse{
			{
				ToolCalls: []provider.ToolCall{
					{
						ID:        "call_slow",
						Name:      "write_file",
						Arguments: string(rawArgs),
					},
				},
				Protocol: "chat",
			},
			{
				Content:  "finished",
				Protocol: "chat",
			},
		},
	}

	var (
		mu          sync.Mutex
		gotDeadline time.Duration
		sawCanceled bool
	)
	done := make(chan struct{})

	engine := NewEngine(
		mockProv,
		"test-model",
		5,
		reg,
		memory.NewManager(dir),
		nil,
		WithWorkspaceDir(dir),
		WithPostEditDiagnostics(func(ctx context.Context, _ []string) string {
			defer close(done)
			var dl time.Duration
			if deadline, ok := ctx.Deadline(); ok {
				dl = time.Until(deadline)
			}
			<-ctx.Done()
			mu.Lock()
			gotDeadline = dl
			sawCanceled = true
			mu.Unlock()
			return "late diagnostics"
		}),
	)

	start := time.Now()
	out, err := engine.Run(context.Background(), "write slow file")
	elapsed := time.Since(start)
	<-done
	if err != nil {
		t.Fatalf("engine.Run should not fail on diagnostics timeout: %v", err)
	}
	if out != "finished" {
		t.Fatalf("unexpected output: %q", out)
	}
	mu.Lock()
	defer mu.Unlock()
	if !sawCanceled {
		t.Fatal("expected diagnostics callback context to be canceled by timeout")
	}
	if gotDeadline <= 0 || gotDeadline > 2500*time.Millisecond {
		t.Fatalf("expected ~2s deadline, got %v", gotDeadline)
	}
	if elapsed > 4*time.Second {
		t.Fatalf("engine took too long on timeout: %v", elapsed)
	}
	if strings.Contains(mockProv.seenToolContent, "[LSP Diagnostics]") {
		t.Fatalf("timed-out diagnostics should not be appended, got %q", mockProv.seenToolContent)
	}
}

type capturingToolResultProvider struct {
	responses       []*provider.GenerateResponse
	calls           int
	seenToolContent string
}

func (p *capturingToolResultProvider) Protocol() string { return "chat" }

func (p *capturingToolResultProvider) Generate(_ context.Context, req provider.GenerateRequest) (*provider.GenerateResponse, error) {
	for _, m := range req.Messages {
		if m.OfTool != nil && m.OfTool.Content.OfString.Valid() {
			p.seenToolContent = m.OfTool.Content.OfString.Value
		}
	}
	if p.calls >= len(p.responses) {
		return &provider.GenerateResponse{Protocol: "chat"}, nil
	}
	resp := p.responses[p.calls]
	p.calls++
	return resp, nil
}
