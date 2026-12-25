package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hoangndst/buddy-agent/internal/agent/provider"
	"github.com/hoangndst/buddy-agent/internal/memory"
	"github.com/hoangndst/buddy-agent/internal/persistence"
	"github.com/hoangndst/buddy-agent/internal/policy"
	"github.com/hoangndst/buddy-agent/internal/tools"
)

type scriptedProvider struct {
	mu       sync.Mutex
	protocol string
	reqs     []provider.GenerateRequest
	fn       func(call int, req provider.GenerateRequest) (*provider.GenerateResponse, error)
	calls    int
}

func (p *scriptedProvider) Protocol() string {
	if p.protocol != "" {
		return p.protocol
	}
	return "chat"
}

func (p *scriptedProvider) Generate(_ context.Context, req provider.GenerateRequest) (*provider.GenerateResponse, error) {
	p.mu.Lock()
	p.calls++
	call := p.calls
	p.reqs = append(p.reqs, req)
	fn := p.fn
	p.mu.Unlock()
	return fn(call, req)
}

func TestEngine_TransientRetriesWithBackoffAndFailFast(t *testing.T) {
	dir := t.TempDir()
	reg := tools.NewRegistry(1000)

	// 1. Retries 429 (with Retry-After) + 503 + EOF and succeeds on attempt 4.
	var sleeps []time.Duration
	prov := &scriptedProvider{
		fn: func(call int, _ provider.GenerateRequest) (*provider.GenerateResponse, error) {
			switch call {
			case 1:
				return nil, &provider.HTTPStatusError{Provider: "anthropic", StatusCode: http.StatusTooManyRequests, Message: "rate limited", RetryAfter: 1500 * time.Millisecond}
			case 2:
				return nil, &provider.HTTPStatusError{Provider: "anthropic", StatusCode: http.StatusServiceUnavailable, Message: "overloaded"}
			case 3:
				return nil, io.ErrUnexpectedEOF
			default:
				return &provider.GenerateResponse{Content: "success after retries", Protocol: "anthropic"}, nil
			}
		},
	}

	eng := NewEngine(
		prov, "test-model", 5, reg, memory.NewManager(dir), nil,
		WithRetryPolicy(provider.RetryPolicy{
			MaxRetries: 3,
			BaseDelay:  100 * time.Millisecond,
			MaxDelay:   5 * time.Second,
			Sleep: func(_ context.Context, d time.Duration) error {
				sleeps = append(sleeps, d)
				return nil
			},
			RandFloat64: func() float64 { return 0.5 },
		}),
	)

	out, err := eng.Run(context.Background(), "retry test")
	if err != nil {
		t.Fatalf("expected recovery after transient errors, got %v", err)
	}
	if out != "success after retries" {
		t.Fatalf("unexpected output: %q", out)
	}
	if prov.calls != 4 {
		t.Fatalf("expected 4 provider attempts, got %d", prov.calls)
	}
	if len(sleeps) != 3 || sleeps[0] != 1500*time.Millisecond {
		t.Fatalf("unexpected backoff sleeps: %v", sleeps)
	}

	// 2. Fail-fast on 401 Unauthorized.
	authProv := &scriptedProvider{
		fn: func(_ int, _ provider.GenerateRequest) (*provider.GenerateResponse, error) {
			return nil, &provider.HTTPStatusError{Provider: "anthropic", StatusCode: http.StatusUnauthorized, Message: "invalid api key"}
		},
	}
	authEng := NewEngine(
		authProv, "test-model", 5, reg, memory.NewManager(dir), nil,
		WithRetryPolicy(provider.RetryPolicy{
			MaxRetries: 3,
			BaseDelay:  time.Millisecond,
			Sleep:      func(_ context.Context, _ time.Duration) error { return nil },
		}),
	)
	if _, err := authEng.Run(context.Background(), "auth fail"); err == nil {
		t.Fatal("expected error on 401")
	}
	if authProv.calls != 1 {
		t.Fatalf("expected fail-fast (1 attempt) on 401, got %d", authProv.calls)
	}

	// 3. Respects context cancellation during backoff.
	ctx, cancel := context.WithCancel(context.Background())
	cancelProv := &scriptedProvider{
		fn: func(_ int, _ provider.GenerateRequest) (*provider.GenerateResponse, error) {
			return nil, &provider.HTTPStatusError{Provider: "gemini", StatusCode: http.StatusTooManyRequests, Message: "rate limit"}
		},
	}
	cancelEng := NewEngine(
		cancelProv, "test-model", 5, reg, memory.NewManager(dir), nil,
		WithRetryPolicy(provider.RetryPolicy{
			MaxRetries: 3,
			BaseDelay:  5 * time.Second,
			Sleep: func(sleepCtx context.Context, _ time.Duration) error {
				cancel()
				return sleepCtx.Err()
			},
		}),
	)
	if _, err := cancelEng.Run(ctx, "cancel during backoff"); !errors.Is(err, context.Canceled) {
		t.Fatalf("expected context.Canceled, got %v", err)
	}
	if cancelProv.calls != 1 {
		t.Fatalf("expected 1 attempt before cancel, got %d", cancelProv.calls)
	}
}

type parallelTestTool struct {
	name     string
	readOnly bool
	execFn   func(ctx context.Context, args json.RawMessage) (string, error)
}

func (p *parallelTestTool) Name() string        { return p.name }
func (p *parallelTestTool) Description() string { return "test tool" }
func (p *parallelTestTool) Parameters() any     { return map[string]any{"type": "object"} }
func (p *parallelTestTool) ReadOnly() bool      { return p.readOnly }
func (p *parallelTestTool) Execute(ctx context.Context, args json.RawMessage) (string, error) {
	return p.execFn(ctx, args)
}

func TestEngine_ParallelReadOnlyToolsOrderingConcurrencyAndPanics(t *testing.T) {
	dir := t.TempDir()
	reg := tools.NewRegistry(10000)

	var active int32
	var maxObserved int32
	var mu sync.Mutex
	var writeObservedAfter []string

	// Barrier ensures first 2 read calls actually overlap concurrently.
	started := make(chan string, 4)
	release := make(chan struct{})

	reg.Register(&parallelTestTool{
		name:     "ro_tool",
		readOnly: true,
		execFn: func(_ context.Context, args json.RawMessage) (string, error) {
			var a struct {
				ID    string `json:"id"`
				Panic bool   `json:"panic"`
			}
			_ = json.Unmarshal(args, &a)
			cur := atomic.AddInt32(&active, 1)
			for {
				prev := atomic.LoadInt32(&maxObserved)
				if cur <= prev || atomic.CompareAndSwapInt32(&maxObserved, prev, cur) {
					break
				}
			}
			defer atomic.AddInt32(&active, -1)

			if a.ID == "r1" || a.ID == "r2" {
				started <- a.ID
				<-release
				if a.ID == "r1" {
					// Finish r1 slightly slower than r2 to verify deterministic ordering.
					time.Sleep(15 * time.Millisecond)
				}
			}
			if a.Panic {
				panic("boom in parallel tool")
			}
			mu.Lock()
			writeObservedAfter = append(writeObservedAfter, a.ID)
			mu.Unlock()
			return "result:" + a.ID, nil
		},
	})

	reg.Register(&parallelTestTool{
		name:     "mut_tool",
		readOnly: false,
		execFn: func(_ context.Context, _ json.RawMessage) (string, error) {
			if got := atomic.LoadInt32(&active); got != 0 {
				t.Errorf("mutating tool ran while %d read-only tools were still active", got)
			}
			mu.Lock()
			writeObservedAfter = append(writeObservedAfter, "MUT")
			mu.Unlock()
			return "result:MUT", nil
		},
	})

	// Release the barrier once both r1 and r2 are running simultaneously.
	go func() {
		<-started
		<-started
		close(release)
	}()

	prov := &scriptedProvider{
		fn: func(call int, _ provider.GenerateRequest) (*provider.GenerateResponse, error) {
			if call == 1 {
				return &provider.GenerateResponse{
					ToolCalls: []provider.ToolCall{
						{ID: "c1", Name: "ro_tool", Arguments: `{"id":"r1"}`},
						{ID: "c2", Name: "ro_tool", Arguments: `{"id":"r2"}`},
						{ID: "c3", Name: "mut_tool", Arguments: `{}`},
						{ID: "c4", Name: "ro_tool", Arguments: `{"id":"r3","panic":true}`},
						{ID: "c5", Name: "ro_tool", Arguments: `{"id":"r4"}`},
					},
				}, nil
			}
			return &provider.GenerateResponse{Content: "all done"}, nil
		},
	}

	var resultOrder []string
	var resultContents []string
	eng := NewEngine(prov, "test-model", 5, reg, memory.NewManager(dir), func(ev Event) {
		if ev.Type == EventToolResult {
			resultOrder = append(resultOrder, ev.ToolCallID)
			resultContents = append(resultContents, ev.ToolResult)
		}
	}, WithMaxConcurrentTools(4))

	out, err := eng.Run(context.Background(), "run parallel batch")
	if err != nil {
		t.Fatalf("Engine.Run failed: %v", err)
	}
	if out != "all done" {
		t.Fatalf("unexpected output: %q", out)
	}
	if got := atomic.LoadInt32(&maxObserved); got < 2 {
		t.Fatalf("expected concurrent execution (>=2 active), observed max %d", got)
	}

	wantOrder := []string{"c1", "c2", "c3", "c4", "c5"}
	if strings.Join(resultOrder, ",") != strings.Join(wantOrder, ",") {
		t.Fatalf("expected deterministic result order %v, got %v", wantOrder, resultOrder)
	}
	if resultContents[0] != "result:r1" || resultContents[1] != "result:r2" || resultContents[2] != "result:MUT" || !strings.Contains(resultContents[3], "Tool panic: boom in parallel tool") || resultContents[4] != "result:r4" {
		t.Fatalf("unexpected tool results: %#v", resultContents)
	}
	// Verify MUT ran strictly after r1 & r2 and before r4.
	mutIdx := -1
	for i, v := range writeObservedAfter {
		if v == "MUT" {
			mutIdx = i
		}
	}
	if mutIdx != 2 {
		t.Fatalf("expected MUT to execute after r1/r2 and before r4, got execution trace %v", writeObservedAfter)
	}
}

func TestEngine_ApprovalAlwaysRunsSequentially(t *testing.T) {
	dir := t.TempDir()
	reg := tools.NewRegistry(1000)
	reg.Register(tools.NewReadFileTool(dir))

	var interceptorCalls int32
	prov := &scriptedProvider{
		fn: func(call int, _ provider.GenerateRequest) (*provider.GenerateResponse, error) {
			if call == 1 {
				return &provider.GenerateResponse{
					ToolCalls: []provider.ToolCall{
						{ID: "c1", Name: "read_file", Arguments: `{"path":"missing1.txt"}`},
						{ID: "c2", Name: "read_file", Arguments: `{"path":"missing2.txt"}`},
					},
				}, nil
			}
			return &provider.GenerateResponse{Content: "done"}, nil
		},
	}

	eng := NewEngine(
		prov, "test-model", 5, reg, memory.NewManager(dir), nil,
		WithExecutionPolicy(policy.Policy{Approval: "always", Sandbox: "read-only"}),
		WithToolInterceptor(func(_ context.Context, _ string, _ json.RawMessage) (bool, json.RawMessage, error) {
			atomic.AddInt32(&interceptorCalls, 1)
			return true, nil, nil
		}),
	)

	if _, err := eng.Run(context.Background(), "read files"); err != nil {
		t.Fatalf("Engine.Run failed: %v", err)
	}
	if got := atomic.LoadInt32(&interceptorCalls); got != 2 {
		t.Fatalf("expected approval interceptor to be invoked for both calls under Approval=always, got %d", got)
	}
}

func TestEngine_ParallelSubagentFanOutAndModelOverrides(t *testing.T) {
	dir := t.TempDir()
	dbPath := filepath.Join(dir, "test.db")
	store, err := persistence.NewSQLiteStore(dbPath)
	if err != nil {
		t.Fatalf("NewSQLiteStore failed: %v", err)
	}
	defer func() { _ = store.Close() }()

	reg := tools.NewRegistry(10000)
	reg.Register(tools.NewReadFileTool(dir))

	var activeChildren int32
	var maxChildren int32
	var seenMu sync.Mutex
	seenModels := make(map[string]string) // task snippet -> model|effort

	childBarrier := make(chan struct{}, 3)
	releaseChildren := make(chan struct{})

	// Parent turn 1 spawns 3 concurrent subagents with different model & reasoning_effort overrides.
	var parentCalls int32
	prov := &scriptedProvider{
		fn: func(_ int, req provider.GenerateRequest) (*provider.GenerateResponse, error) {
			// Detect whether this is a child subagent request by checking system prompt.
			isChild := false
			taskMarker := ""
			for _, m := range req.Messages {
				if m.OfSystem != nil && m.OfSystem.Content.OfString.Valid() && strings.Contains(m.OfSystem.Content.OfString.Value, "specialized subagent") {
					isChild = true
				}
				if m.OfUser != nil && m.OfUser.Content.OfString.Valid() {
					taskMarker = m.OfUser.Content.OfString.Value
				}
			}

			if !isChild {
				n := atomic.AddInt32(&parentCalls, 1)
				if n == 1 {
					return &provider.GenerateResponse{
						ToolCalls: []provider.ToolCall{
							{ID: "sub1", Name: "invoke_subagent", Arguments: `{"task":"research-A","role":"researcher","model":"fast-mini","reasoning_effort":"low"}`},
							{ID: "sub2", Name: "invoke_subagent", Arguments: `{"task":"research-B","role":"researcher","model":"strong-pro","reasoning_effort":"high"}`},
							{ID: "sub3", Name: "invoke_subagent", Arguments: `{"task":"research-C","role":"researcher"}`},
						},
						Usage: provider.TokenUsage{PromptTokens: 10, CompletionTokens: 10, TotalTokens: 20},
					}, nil
				}
				return &provider.GenerateResponse{
					Content: "synthesized all 3 subagents",
					Usage:   provider.TokenUsage{PromptTokens: 10, CompletionTokens: 5, TotalTokens: 15},
				}, nil
			}

			cur := atomic.AddInt32(&activeChildren, 1)
			for {
				prev := atomic.LoadInt32(&maxChildren)
				if cur <= prev || atomic.CompareAndSwapInt32(&maxChildren, prev, cur) {
					break
				}
			}
			defer atomic.AddInt32(&activeChildren, -1)

			childBarrier <- struct{}{}
			<-releaseChildren

			seenMu.Lock()
			seenModels[taskMarker] = req.Model + "|" + req.ReasoningEffort
			seenMu.Unlock()

			return &provider.GenerateResponse{
				Content: "findings for " + taskMarker,
				Usage:   provider.TokenUsage{PromptTokens: 100, CompletionTokens: 20, TotalTokens: 120},
			}, nil
		},
	}

	go func() {
		<-childBarrier
		<-childBarrier
		<-childBarrier
		close(releaseChildren)
	}()

	// Intentionally non-mutex-protected event slice to catch any event handler race under -race.
	var events []Event
	handler := func(ev Event) {
		events = append(events, ev)
	}

	subTool := NewInvokeSubagentTool(SubagentToolConfig{
		ParentRegistry:  reg,
		Provider:        prov,
		Model:           "parent-default-model",
		ReasoningEffort: "medium",
		WorkspaceDir:    dir,
		Store:           store,
		EventHandler:    handler,
		MaxCalls:        5,
	})
	reg.Register(subTool)

	eng := NewEngine(
		prov, "parent-default-model", 5, reg, memory.NewManager(dir), handler,
		WithStore(store),
		WithWorkspaceDir(dir),
		WithReasoningEffort("medium"),
	)

	out, err := eng.Run(context.Background(), "fan out research")
	if err != nil {
		t.Fatalf("Engine.Run failed: %v", err)
	}
	if out != "synthesized all 3 subagents" {
		t.Fatalf("unexpected output: %q", out)
	}
	if got := atomic.LoadInt32(&maxChildren); got < 3 {
		t.Fatalf("expected all 3 subagents to run concurrently, max observed=%d", got)
	}
	if subTool.CallCount() != 3 {
		t.Fatalf("expected subagent CallCount=3, got %d", subTool.CallCount())
	}
	if subTool.ChildUsage().TotalTokens != 360 {
		t.Fatalf("expected ChildUsage TotalTokens=360, got %d", subTool.ChildUsage().TotalTokens)
	}

	seenMu.Lock()
	defer seenMu.Unlock()
	if seenModels["research-A"] != "fast-mini|low" {
		t.Fatalf("expected research-A override fast-mini|low, got %q", seenModels["research-A"])
	}
	if seenModels["research-B"] != "strong-pro|high" {
		t.Fatalf("expected research-B override strong-pro|high, got %q", seenModels["research-B"])
	}
	if seenModels["research-C"] != "parent-default-model|medium" {
		t.Fatalf("expected research-C default parent-default-model|medium, got %q", seenModels["research-C"])
	}
}

func TestSubagentTool_InvalidReasoningEffortRejected(t *testing.T) {
	subTool := NewInvokeSubagentTool(SubagentToolConfig{
		Provider: &scriptedProvider{},
		Model:    "default-model",
	})
	_, err := subTool.Execute(context.Background(), json.RawMessage(`{"task":"x","reasoning_effort":"turbo"}`))
	if err == nil || !strings.Contains(err.Error(), "invalid reasoning_effort") {
		t.Fatalf("expected invalid reasoning_effort error, got %v", err)
	}
	if subTool.CallCount() != 0 {
		t.Fatalf("expected invalid args not to consume call quota, got %d", subTool.CallCount())
	}
}

func TestEngine_StallGuardActiveWithPositiveMaxSteps(t *testing.T) {
	dir := t.TempDir()
	reg := tools.NewRegistry(1000)
	reg.Register(&parallelTestTool{
		name:     "noop_tool",
		readOnly: true,
		execFn: func(_ context.Context, _ json.RawMessage) (string, error) {
			return "same output", nil
		},
	})

	prov := &scriptedProvider{
		fn: func(call int, _ provider.GenerateRequest) (*provider.GenerateResponse, error) {
			return &provider.GenerateResponse{
				ToolCalls: []provider.ToolCall{
					{ID: fmt.Sprintf("call_%d", call), Name: "noop_tool", Arguments: `{"x":1}`},
				},
			}, nil
		},
	}

	eng := NewEngine(prov, "test-model", 10, reg, memory.NewManager(dir), nil)
	_, err := eng.Run(context.Background(), "stuck loop")
	if err == nil || !strings.Contains(err.Error(), "without progress") {
		t.Fatalf("expected stallGuard error even with maxSteps=10, got %v", err)
	}
	if prov.calls != 4 {
		t.Fatalf("expected stallGuard to halt at step 4 (not burn all 10 steps), got %d calls", prov.calls)
	}
}

func TestEngine_ParallelToolsCumulativeByteCapDeterministic(t *testing.T) {
	dir := t.TempDir()
	reg := tools.NewRegistry(100000)
	reg.Register(&parallelTestTool{
		name:     "big_ro",
		readOnly: true,
		execFn: func(_ context.Context, args json.RawMessage) (string, error) {
			var a struct {
				ID string `json:"id"`
			}
			_ = json.Unmarshal(args, &a)
			return a.ID + ":" + strings.Repeat("x", 4000), nil
		},
	})

	prov := &scriptedProvider{
		fn: func(call int, _ provider.GenerateRequest) (*provider.GenerateResponse, error) {
			if call == 1 {
				return &provider.GenerateResponse{
					ToolCalls: []provider.ToolCall{
						{ID: "b1", Name: "big_ro", Arguments: `{"id":"first"}`},
						{ID: "b2", Name: "big_ro", Arguments: `{"id":"second"}`},
						{ID: "b3", Name: "big_ro", Arguments: `{"id":"third"}`},
					},
				}, nil
			}
			return &provider.GenerateResponse{Content: "done"}, nil
		},
	}

	var results []string
	// Small maxContextTokens forces a tight per-turn byte cap so b1 passes and b3 is truncated deterministically.
	eng := NewEngine(prov, "test-model", 5, reg, memory.NewManager(dir), func(ev Event) {
		if ev.Type == EventToolResult {
			results = append(results, ev.ToolResult)
		}
	}, WithMaxContextTokens(8000))

	if _, err := eng.Run(context.Background(), "byte cap parallel"); err != nil {
		t.Fatalf("Engine.Run failed: %v", err)
	}
	if len(results) != 3 {
		t.Fatalf("expected 3 tool results, got %d", len(results))
	}
	if !strings.HasPrefix(results[0], "first:") {
		t.Fatalf("expected first tool result to remain untruncated, got %q", results[0][:min(40, len(results[0]))])
	}
	if !strings.Contains(results[2], "cumulative turn output limit reached") {
		t.Fatalf("expected third tool result to be capped by cumulative turn output limit, got %q", results[2][:min(80, len(results[2]))])
	}
}
