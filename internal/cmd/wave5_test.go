package cmd

import (
	"bytes"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/hoangndst/buddy-agent/internal/agent"
	"github.com/hoangndst/buddy-agent/internal/daemon/protocol"
	"github.com/hoangndst/buddy-agent/internal/ext"
	"github.com/hoangndst/buddy-agent/internal/tui"
)

type stubForkClient struct {
	conversationAPI
	forkCalledWith protocol.ConversationForkParams
	forkResult     *protocol.ConversationForkResult
	forkErr        error
}

func (s *stubForkClient) ForkConversation(params protocol.ConversationForkParams) (*protocol.ConversationForkResult, error) {
	s.forkCalledWith = params
	return s.forkResult, s.forkErr
}

func TestCustomSlashCommandExpansion(t *testing.T) {
	m := &conversationTUI{
		ui: tui.NewModel(tui.Header{}),
		customCommands: map[string]ext.CustomCommand{
			"/review": {
				Name:        "review",
				Description: "Review staged changes",
				Body:        "Please review these files: $ARGUMENTS",
			},
			"/audit": {
				Name:        "audit",
				Description: "Run audit",
				Body:        "Run a security audit.",
			},
		},
	}

	cmd := m.handlePromptInput("/review internal/cmd/root.go")
	if cmd == nil {
		t.Fatal("expected action command for custom slash command")
	}
	msg, ok := cmd().(tui.ActionMsg)
	if !ok {
		t.Fatalf("expected tui.ActionMsg, got %T", cmd())
	}
	if msg.Action.Kind != tui.ActionSubmitPrompt {
		t.Fatalf("expected ActionSubmitPrompt, got %v", msg.Action.Kind)
	}
	want := "Please review these files: internal/cmd/root.go"
	if msg.Action.Prompt != want {
		t.Fatalf("expanded prompt = %q, want %q", msg.Action.Prompt, want)
	}

	cmd2 := m.handlePromptInput("/audit auth package")
	msg2, ok := cmd2().(tui.ActionMsg)
	if !ok {
		t.Fatalf("expected tui.ActionMsg, got %T", cmd2())
	}
	if !strings.Contains(msg2.Action.Prompt, "Run a security audit.") || !strings.Contains(msg2.Action.Prompt, "auth package") {
		t.Fatalf("unexpected expanded prompt: %q", msg2.Action.Prompt)
	}
}

func TestForkSlashCommand(t *testing.T) {
	stub := &stubForkClient{
		forkResult: &protocol.ConversationForkResult{
			SourceConversationID: "conv-src",
			ConversationID:       "conv-fork-1",
		},
	}
	m := &conversationTUI{
		client:       stub,
		conversation: "conv-src",
		ui:           tui.NewModel(tui.Header{}),
	}

	cmd := m.handlePromptInput("/fork")
	if cmd == nil {
		t.Fatal("expected async fork command")
	}
	msg, ok := cmd().(conversationForkedMsg)
	if !ok {
		t.Fatalf("expected conversationForkedMsg, got %T", cmd())
	}
	if stub.forkCalledWith.ConversationID != "conv-src" {
		t.Fatalf("fork called with %q, want %q", stub.forkCalledWith.ConversationID, "conv-src")
	}
	if msg.result == nil || msg.result.ConversationID != "conv-fork-1" {
		t.Fatalf("unexpected fork result: %+v", msg.result)
	}
}

func TestHeadlessEmitterStreamAndJSON(t *testing.T) {
	if err := validateOutputFormat("text"); err != nil {
		t.Fatalf("text should be valid: %v", err)
	}
	if err := validateOutputFormat("json"); err != nil {
		t.Fatalf("json should be valid: %v", err)
	}
	if err := validateOutputFormat("stream-json"); err != nil {
		t.Fatalf("stream-json should be valid: %v", err)
	}
	if err := validateOutputFormat("yaml"); err == nil {
		t.Fatal("expected error for invalid output format")
	}

	var buf bytes.Buffer
	em := &headlessEmitter{w: &buf, stream: true}
	em.emit(map[string]any{"type": "init", "session_id": "s1"})
	em.handleEvent(agent.Event{Type: agent.EventTextDelta, Content: "hello"})
	em.handleEvent(agent.Event{Type: agent.EventReasoningDelta, Content: "thinking"})
	em.handleEvent(agent.Event{Type: agent.EventToolCall, Step: 1, ToolCallID: "c1", ToolName: "repo_map", ToolArgs: "{}"})
	em.handleEvent(agent.Event{Type: agent.EventToolResult, Step: 1, ToolCallID: "c1", ToolName: "repo_map", ToolResult: "ok", ToolExitCode: 0, Duration: 12 * time.Millisecond})
	em.writeJSON(map[string]any{"type": "result", "session_id": "s1", "text": "hello", "is_error": false})

	lines := strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 6 {
		t.Fatalf("expected 6 NDJSON lines, got %d:\n%s", len(lines), buf.String())
	}
	wantTypes := []string{"init", "text_delta", "reasoning_delta", "tool_start", "tool_result", "result"}
	for i, line := range lines {
		var obj map[string]any
		if err := json.Unmarshal([]byte(line), &obj); err != nil {
			t.Fatalf("line %d is invalid JSON: %v", i, err)
		}
		if obj["type"] != wantTypes[i] {
			t.Fatalf("line %d type = %v, want %q", i, obj["type"], wantTypes[i])
		}
	}

	// Non-streaming JSON mode emits only explicit writeJSON result.
	buf.Reset()
	jsonEm := &headlessEmitter{w: &buf, stream: false}
	jsonEm.handleEvent(agent.Event{Type: agent.EventTextDelta, Content: "ignored"})
	jsonEm.writeJSON(map[string]any{"type": "result", "text": "done", "is_error": false})
	lines = strings.Split(strings.TrimSpace(buf.String()), "\n")
	if len(lines) != 1 {
		t.Fatalf("expected 1 JSON line in json mode, got %d:\n%s", len(lines), buf.String())
	}
}
