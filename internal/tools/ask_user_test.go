package tools

import (
	"context"
	"encoding/json"
	"errors"
	"strings"
	"testing"
)

func TestAskUserQuestionTool(t *testing.T) {
	tool := NewAskUserQuestionTool(nil)
	if tool.Name() != "ask_user_question" {
		t.Fatalf("unexpected name: %q", tool.Name())
	}
	if !tool.WorkspaceConfined() {
		t.Fatal("expected WorkspaceConfined() == true")
	}

	// Nil handler returns clear non-interactive error
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"question":"Proceed?"}`)); err == nil || !strings.Contains(err.Error(), "non-interactive") {
		t.Fatalf("expected non-interactive error, got %v", err)
	}

	// Empty question rejected
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"question":"   "}`)); err == nil {
		t.Fatal("expected error for empty question")
	}

	// Valid handler invocation with options and multi_select
	var got AskUserRequest
	tool.SetHandler(func(ctx context.Context, req AskUserRequest) (string, error) {
		got = req
		return "Option A, Option B", nil
	})
	ans, err := tool.Execute(context.Background(), json.RawMessage(`{"question":"Which targets?","options":["Option A","  Option B  ",""],"multi_select":true}`))
	if err != nil {
		t.Fatalf("unexpected error: %v", err)
	}
	if ans != "Option A, Option B" {
		t.Fatalf("unexpected answer: %q", ans)
	}
	if got.Question != "Which targets?" || !got.MultiSelect || len(got.Options) != 2 || got.Options[1] != "Option B" {
		t.Fatalf("unexpected request: %+v", got)
	}

	// Handler error propagation
	tool.SetHandler(func(ctx context.Context, req AskUserRequest) (string, error) {
		return "", errors.New("user cancelled")
	})
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"question":"Continue?"}`)); err == nil || !strings.Contains(err.Error(), "user cancelled") {
		t.Fatalf("expected wrapped handler error, got %v", err)
	}
}
