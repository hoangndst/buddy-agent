package tools

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"sync"
	"testing"
)

func TestTodoWriteToolAndStore(t *testing.T) {
	store := NewTodoStore()
	tool := NewTodoWriteTool(store)

	if tool.Name() != "todo_write" {
		t.Errorf("Name() = %q, want todo_write", tool.Name())
	}
	var _ Tool = tool

	if items := store.Items(); len(items) != 0 {
		t.Fatalf("expected empty initial store, got %v", items)
	}

	var calls int
	var last []TodoItem
	store.OnChange(func(items []TodoItem) {
		calls++
		// Verify calling Items() inside callback does not deadlock.
		_ = store.Items()
		last = items
	})
	store.OnChange(nil) // should be ignored safely

	args := json.RawMessage(`{
		"todos": [
			{"id": "1", "content": "Write rules", "status": "completed"},
			{"id": "2", "content": "Write web_fetch", "status": "in_progress"},
			{"id": "3", "content": "Write tests", "status": "pending"}
		]
	}`)
	out, err := tool.Execute(context.Background(), args)
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	if !strings.Contains(out, "3 total") || !strings.Contains(out, "1 pending") ||
		!strings.Contains(out, "1 in_progress") || !strings.Contains(out, "1 completed") {
		t.Errorf("unexpected summary: %q", out)
	}
	if calls != 1 {
		t.Errorf("OnChange called %d times, want 1", calls)
	}
	if len(last) != 3 || last[1].Status != TodoInProgress {
		t.Errorf("unexpected snapshot: %+v", last)
	}

	// Mutating returned slice must not affect store state.
	got := store.Items()
	got[0].Content = "MUTATED"
	if store.Items()[0].Content != "Write rules" {
		t.Error("store state was mutated through returned slice")
	}
}

func TestTodoWriteValidation(t *testing.T) {
	tool := NewTodoWriteTool(nil)
	invalidInputs := []string{
		`{}`,
		`{"todos": [{"id": "", "content": "x", "status": "pending"}]}`,
		`{"todos": [{"id": "1", "content": "", "status": "pending"}]}`,
		`{"todos": [{"id": "1", "content": "x", "status": "done"}]}`,
		`{"todos": [{"id": "1", "content": "a", "status": "pending"}, {"id": "1", "content": "b", "status": "completed"}]}`,
		`not json`,
	}

	for _, raw := range invalidInputs {
		if _, err := tool.Execute(context.Background(), json.RawMessage(raw)); err == nil {
			t.Errorf("expected validation error for %s", raw)
		}
	}
}

func TestTodoStoreConcurrent(t *testing.T) {
	store := NewTodoStore()
	var mu sync.Mutex
	var notifications int
	store.OnChange(func(items []TodoItem) {
		mu.Lock()
		notifications++
		mu.Unlock()
	})

	const workers = 10
	const iters = 20
	var wg sync.WaitGroup
	for w := range workers {
		wg.Add(1)
		go func(id int) {
			defer wg.Done()
			for i := range iters {
				_ = store.Set([]TodoItem{
					{ID: fmt.Sprintf("w%d", id), Content: fmt.Sprintf("task %d", i), Status: TodoInProgress},
				})
				_ = store.Items()
			}
		}(w)
	}
	wg.Wait()

	mu.Lock()
	defer mu.Unlock()
	if notifications != workers*iters {
		t.Errorf("notifications = %d, want %d", notifications, workers*iters)
	}
}
