package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"

	"github.com/hoangndst/buddy-agent/internal/memory"
	"github.com/hoangndst/buddy-agent/internal/tools"
	"github.com/openai/openai-go"
)

func TestSubagentInheritsParentToolApproval(t *testing.T) {
	workspace := t.TempDir()
	registry := tools.NewRegistry(1000)
	registry.Register(tools.NewWriteFileTool(workspace))
	calls := []openai.ChatCompletionMessageToolCall{
		{ID: "allowed", Function: openai.ChatCompletionMessageToolCallFunction{Name: "write_file", Arguments: `{"path":"allowed.txt","content":"yes"}`}},
		{ID: "denied", Function: openai.ChatCompletionMessageToolCallFunction{Name: "write_file", Arguments: `{"path":"denied.txt","content":"no"}`}},
	}
	provider := &mockChatClient{responses: []*openai.ChatCompletion{
		{Choices: []openai.ChatCompletionChoice{{Message: openai.ChatCompletionMessage{Role: "assistant", ToolCalls: calls}}}},
		{Choices: []openai.ChatCompletionChoice{{Message: openai.ChatCompletionMessage{Role: "assistant", Content: "done"}}}},
	}}
	var approvals int
	interceptor := func(_ context.Context, name string, _ json.RawMessage) (bool, json.RawMessage, error) {
		approvals++
		if name != "write_file" {
			t.Fatalf("approval tool = %q", name)
		}
		return approvals == 1, nil, nil
	}
	sub := NewInvokeSubagentTool(SubagentToolConfig{ParentRegistry: registry, Provider: provider, Model: "test", WorkspaceDir: workspace})
	registry.Register(sub)
	NewEngine(provider, "test", 3, registry, memory.NewManager(workspace), func(Event) {}, WithToolInterceptor(interceptor))

	if _, err := sub.Execute(context.Background(), json.RawMessage(`{"task":"write","role":"worker"}`)); err != nil {
		t.Fatal(err)
	}
	if approvals != 2 {
		t.Fatalf("approval calls = %d, want 2", approvals)
	}
	if b, err := os.ReadFile(filepath.Join(workspace, "allowed.txt")); err != nil || string(b) != "yes" {
		t.Fatalf("allowed side effect = %q, %v", b, err)
	}
	if _, err := os.Stat(filepath.Join(workspace, "denied.txt")); !os.IsNotExist(err) {
		t.Fatalf("denied tool executed: %v", err)
	}
}
