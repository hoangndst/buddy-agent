package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
)

const (
	// TodoPending marks a task not yet started.
	TodoPending = "pending"
	// TodoInProgress marks a task currently being worked on.
	TodoInProgress = "in_progress"
	// TodoCompleted marks a finished task.
	TodoCompleted = "completed"
)

// TodoItem represents a single entry in the agent's structured task checklist.
type TodoItem struct {
	ID      string `json:"id"`
	Content string `json:"content"`
	Status  string `json:"status"`
}

// TodoStore is a thread-safe store backing the todo_write tool so the daemon
// and TUI can observe live checklist updates.
type TodoStore struct {
	mu        sync.RWMutex
	items     []TodoItem
	listeners []func([]TodoItem)
}

// NewTodoStore initializes an empty TodoStore.
func NewTodoStore() *TodoStore {
	return &TodoStore{}
}

// Items returns a copy of the current checklist items.
func (s *TodoStore) Items() []TodoItem {
	s.mu.RLock()
	defer s.mu.RUnlock()
	if len(s.items) == 0 {
		return nil
	}
	out := make([]TodoItem, len(s.items))
	copy(out, s.items)
	return out
}

// OnChange registers a callback invoked with a snapshot of the checklist
// whenever items are updated via Set.
func (s *TodoStore) OnChange(fn func([]TodoItem)) {
	if fn == nil {
		return
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	s.listeners = append(s.listeners, fn)
}

// Set replaces the checklist after validating all items and notifies registered
// listeners outside the mutex lock.
func (s *TodoStore) Set(items []TodoItem) error {
	validated := make([]TodoItem, len(items))
	seen := make(map[string]struct{}, len(items))
	for i, item := range items {
		id := strings.TrimSpace(item.ID)
		content := strings.TrimSpace(item.Content)
		status := strings.TrimSpace(item.Status)
		if id == "" {
			return fmt.Errorf("todo[%d]: id cannot be empty", i)
		}
		if content == "" {
			return fmt.Errorf("todo[%d] (%s): content cannot be empty", i, id)
		}
		if _, dup := seen[id]; dup {
			return fmt.Errorf("todo[%d]: duplicate id %q", i, id)
		}
		switch status {
		case TodoPending, TodoInProgress, TodoCompleted:
		default:
			return fmt.Errorf("todo[%d] (%s): invalid status %q (expected pending, in_progress, or completed)", i, id, status)
		}
		seen[id] = struct{}{}
		validated[i] = TodoItem{
			ID:      id,
			Content: content,
			Status:  status,
		}
	}

	s.mu.Lock()
	s.items = validated
	listeners := make([]func([]TodoItem), len(s.listeners))
	copy(listeners, s.listeners)
	s.mu.Unlock()

	for _, fn := range listeners {
		snapshot := make([]TodoItem, len(validated))
		copy(snapshot, validated)
		fn(snapshot)
	}
	return nil
}

// TodoWriteTool lets the agent maintain a structured task checklist backed by
// a thread-safe TodoStore.
type TodoWriteTool struct {
	store *TodoStore
}

// NewTodoWriteTool creates a TodoWriteTool backed by store. If store is nil, a
// new TodoStore is allocated.
func NewTodoWriteTool(store *TodoStore) *TodoWriteTool {
	if store == nil {
		store = NewTodoStore()
	}
	return &TodoWriteTool{store: store}
}

// Store returns the backing TodoStore.
func (t *TodoWriteTool) Store() *TodoStore {
	return t.store
}

// Name returns the tool identifier.
func (t *TodoWriteTool) Name() string {
	return "todo_write"
}

// Description returns a human-readable explanation of the tool.
func (t *TodoWriteTool) Description() string {
	return "Create or update a structured task checklist with pending, in_progress, and completed items."
}

// Parameters returns the JSON schema for todo_write arguments.
func (t *TodoWriteTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"todos": map[string]any{
				"type":        "array",
				"description": "The full updated list of todo items.",
				"items": map[string]any{
					"type": "object",
					"properties": map[string]any{
						"id": map[string]any{
							"type":        "string",
							"description": "Stable unique identifier for the todo item.",
						},
						"content": map[string]any{
							"type":        "string",
							"description": "Clear description of the task.",
						},
						"status": map[string]any{
							"type":        "string",
							"enum":        []string{TodoPending, TodoInProgress, TodoCompleted},
							"description": "Current status of the task.",
						},
					},
					"required": []string{"id", "content", "status"},
				},
			},
		},
		"required": []string{"todos"},
	}
}

type todoWriteInput struct {
	Todos []TodoItem `json:"todos"`
}

// Execute replaces the current checklist in the backing store.
func (t *TodoWriteTool) Execute(_ context.Context, raw json.RawMessage) (string, error) {
	var input todoWriteInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}
	if input.Todos == nil {
		return "", errors.New("todos field is required")
	}
	if err := t.store.Set(input.Todos); err != nil {
		return "", err
	}

	var pending, inProgress, completed int
	for _, item := range input.Todos {
		switch strings.TrimSpace(item.Status) {
		case TodoPending:
			pending++
		case TodoInProgress:
			inProgress++
		case TodoCompleted:
			completed++
		}
	}
	return fmt.Sprintf("Updated todo list (%d total: %d pending, %d in_progress, %d completed).",
		len(input.Todos), pending, inProgress, completed), nil
}
