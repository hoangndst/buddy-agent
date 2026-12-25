package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
)

// AskUserRequest describes a clarifying question posed to the user.
type AskUserRequest struct {
	Question    string   `json:"question"`
	Options     []string `json:"options,omitempty"`
	MultiSelect bool     `json:"multi_select,omitempty"`
}

// AskUserFunc handles an interactive user question and returns the user's answer.
type AskUserFunc func(ctx context.Context, req AskUserRequest) (string, error)

// AskUserQuestionTool lets the agent pause and ask the user a clarifying question
// with optional predefined choices.
type AskUserQuestionTool struct {
	mu      sync.RWMutex
	handler AskUserFunc
}

var _ Tool = (*AskUserQuestionTool)(nil)

// NewAskUserQuestionTool creates a new ask_user_question tool backed by handler.
// If handler is nil, Execute returns a clear non-interactive error.
func NewAskUserQuestionTool(handler AskUserFunc) *AskUserQuestionTool {
	return &AskUserQuestionTool{handler: handler}
}

// SetHandler replaces the interactive question callback.
func (t *AskUserQuestionTool) SetHandler(handler AskUserFunc) {
	t.mu.Lock()
	t.handler = handler
	t.mu.Unlock()
}

func (t *AskUserQuestionTool) Name() string { return "ask_user_question" }

func (t *AskUserQuestionTool) WorkspaceConfined() bool { return true }

func (t *AskUserQuestionTool) Description() string {
	return "Ask the user a clarifying question when requirements are ambiguous or a decision is needed, optionally providing selectable options."
}

func (t *AskUserQuestionTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"question": map[string]any{
				"type":        "string",
				"description": "The clarifying question to ask the user.",
			},
			"options": map[string]any{
				"type": "array",
				"items": map[string]any{
					"type": "string",
				},
				"description": "Optional list of choices to present to the user.",
			},
			"multi_select": map[string]any{
				"type":        "boolean",
				"description": "When true, allow the user to select multiple options.",
			},
		},
		"required": []string{"question"},
	}
}

func (t *AskUserQuestionTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	var req AskUserRequest
	if err := json.Unmarshal(raw, &req); err != nil {
		return "", fmt.Errorf("invalid arguments for ask_user_question: %w", err)
	}
	req.Question = strings.TrimSpace(req.Question)
	if req.Question == "" {
		return "", errors.New("question cannot be empty")
	}

	cleanedOptions := make([]string, 0, len(req.Options))
	for _, opt := range req.Options {
		if trimmed := strings.TrimSpace(opt); trimmed != "" {
			cleanedOptions = append(cleanedOptions, trimmed)
		}
	}
	req.Options = cleanedOptions

	t.mu.RLock()
	handler := t.handler
	t.mu.RUnlock()
	if handler == nil {
		return "", errors.New("ask_user_question is unavailable in non-interactive mode (no user input handler configured)")
	}

	answer, err := handler(ctx, req)
	if err != nil {
		return "", fmt.Errorf("ask_user_question failed: %w", err)
	}
	return strings.TrimSpace(answer), nil
}
