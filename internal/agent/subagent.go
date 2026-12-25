package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/hoangndst/buddy-agent/internal/agent/provider"
	"github.com/hoangndst/buddy-agent/internal/history"
	"github.com/hoangndst/buddy-agent/internal/hooks"
	"github.com/hoangndst/buddy-agent/internal/persistence"
	"github.com/hoangndst/buddy-agent/internal/tools"
)

// DefaultMaxSubagentCalls defines the maximum number of subagent invocations per root session.
const DefaultMaxSubagentCalls = 5

// DefaultChildTimeout defines the execution deadline for child subagents.
const DefaultChildTimeout = 120 * time.Second

// InvokeSubagentArgs defines the parameters expected by InvokeSubagentTool.
type InvokeSubagentArgs struct {
	Task            string `json:"task"`
	Role            string `json:"role,omitempty"`
	MaxSteps        int    `json:"max_steps,omitempty"`
	Model           string `json:"model,omitempty"`
	ReasoningEffort string `json:"reasoning_effort,omitempty"`
}

// InvokeSubagentTool enables an agent to delegate an isolated sub-task to a child agent.
type InvokeSubagentTool struct {
	mu               sync.Mutex
	eventMu          sync.Mutex
	storeMu          sync.Mutex
	depth            int
	callCount        int
	maxCalls         int
	childUsage       persistence.TokenUsage
	parentSessionID  string
	parentTracker    *history.StateTracker
	parentRegistry   *tools.Registry
	provider         provider.ModelProvider
	model            string
	workspaceDir     string
	reasoningEffort  string
	compClient       history.CompletionClient
	store            persistence.Store
	eventHandler     EventHandler
	isLocal          bool
	maxContextTokens int
	toolInterceptor  ToolInterceptor
	hookRunner       *hooks.Runner
}

// SubagentToolConfig specifies dependencies required to instantiate InvokeSubagentTool.
type SubagentToolConfig struct {
	Depth            int
	ParentSessionID  string
	ParentTracker    *history.StateTracker
	ParentRegistry   *tools.Registry
	Provider         provider.ModelProvider
	Model            string
	WorkspaceDir     string
	ReasoningEffort  string
	CompClient       history.CompletionClient
	Store            persistence.Store
	EventHandler     EventHandler
	MaxCalls         int
	IsLocal          bool
	MaxContextTokens int
}

// NewInvokeSubagentTool creates a new InvokeSubagentTool.
func NewInvokeSubagentTool(cfg SubagentToolConfig) *InvokeSubagentTool {
	maxCalls := cfg.MaxCalls
	if maxCalls <= 0 {
		maxCalls = DefaultMaxSubagentCalls
	}
	return &InvokeSubagentTool{
		depth:            cfg.Depth,
		maxCalls:         maxCalls,
		parentSessionID:  cfg.ParentSessionID,
		parentTracker:    cfg.ParentTracker,
		parentRegistry:   cfg.ParentRegistry,
		provider:         cfg.Provider,
		model:            cfg.Model,
		workspaceDir:     cfg.WorkspaceDir,
		reasoningEffort:  cfg.ReasoningEffort,
		compClient:       cfg.CompClient,
		store:            cfg.Store,
		eventHandler:     cfg.EventHandler,
		isLocal:          cfg.IsLocal,
		maxContextTokens: cfg.MaxContextTokens,
	}
}

// Name returns the identifier of the tool.
func (t *InvokeSubagentTool) Name() string {
	return "invoke_subagent"
}

// Description describes the tool's purpose and usage for the LLM.
func (t *InvokeSubagentTool) Description() string {
	return "Delegates a specialized sub-task to an isolated child agent (researcher or worker) with its own context window. Returns a synthesized summary of findings."
}

// Parameters returns the JSON Schema for the tool's arguments.
func (t *InvokeSubagentTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"task": map[string]any{
				"type":        "string",
				"description": "The specific sub-task, question, or research assignment for the subagent to complete.",
			},
			"role": map[string]any{
				"type":        "string",
				"enum":        []string{"researcher", "worker"},
				"description": "Role profile: 'researcher' has read-only file/MCP access without bash; 'worker' has full file and bash access.",
				"default":     "researcher",
			},
			"max_steps": map[string]any{
				"type":        "integer",
				"description": "Maximum number of steps for the subagent (default: 10, max: 15).",
				"default":     10,
			},
			"model": map[string]any{
				"type":        "string",
				"description": "Optional model override for this subagent (e.g. a faster model for lightweight research or a stronger model for complex review).",
			},
			"reasoning_effort": map[string]any{
				"type":        "string",
				"enum":        []string{"none", "low", "medium", "high"},
				"description": "Optional reasoning effort override for this subagent.",
			},
		},
		"required": []string{"task"},
	}
}

// SetParentSessionID sets or updates the parent session ID.
func (t *InvokeSubagentTool) SetParentSessionID(id string) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.parentSessionID = id
}

// SetParentTracker sets or updates the parent state tracker.
func (t *InvokeSubagentTool) SetParentTracker(tracker *history.StateTracker) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.parentTracker = tracker
}

// Reset clears session-scoped delegation count and accumulated child token usage.
func (t *InvokeSubagentTool) Reset() {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.callCount = 0
	t.childUsage = persistence.TokenUsage{}
}

// SetCallCount sets the current number of subagent invocations (used during session resume).
func (t *InvokeSubagentTool) SetCallCount(count int) {
	t.mu.Lock()
	defer t.mu.Unlock()
	t.callCount = count
}

// CallCount returns the current count of subagent invocations.
func (t *InvokeSubagentTool) CallCount() int {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.callCount
}

// ChildUsage returns the cumulative token usage of all child subagents executed by this tool.
func (t *InvokeSubagentTool) ChildUsage() persistence.TokenUsage {
	t.mu.Lock()
	defer t.mu.Unlock()
	return t.childUsage
}

// Execute runs the delegated subagent task synchronously with panic isolation and budget bounds.
// It is safe for concurrent fan-out when multiple invoke_subagent calls appear in one assistant turn.
func (t *InvokeSubagentTool) Execute(ctx context.Context, argsJSON json.RawMessage) (string, error) {
	// 1. Parse and validate arguments before consuming quota
	var args InvokeSubagentArgs
	if err := json.Unmarshal(argsJSON, &args); err != nil {
		return "", fmt.Errorf("invalid arguments for invoke_subagent: %w", err)
	}

	task := strings.TrimSpace(args.Task)
	if task == "" {
		return "", errors.New("task cannot be empty")
	}

	role := strings.ToLower(strings.TrimSpace(args.Role))
	if role != "worker" {
		role = "researcher"
	}

	maxSteps := args.MaxSteps
	if maxSteps <= 0 {
		maxSteps = 10
	} else if maxSteps > 15 {
		maxSteps = 15
	}

	effortOverride := strings.ToLower(strings.TrimSpace(args.ReasoningEffort))
	if effortOverride != "" {
		switch effortOverride {
		case "none", "low", "medium", "high":
		default:
			return "", fmt.Errorf("invalid reasoning_effort %q: must be one of none, low, medium, high", args.ReasoningEffort)
		}
	}

	t.mu.Lock()
	// 2. Enforce strict depth ceiling: subagents cannot delegate
	if t.depth > 0 {
		t.mu.Unlock()
		return "", errors.New("subagents are not permitted to spawn further subagents (depth=1 ceiling enforced)")
	}

	// 3. Horizontal throttling: cap invocations per session
	if t.callCount >= t.maxCalls {
		t.mu.Unlock()
		return fmt.Sprintf("Status: failed\nError: maximum subagent delegation quota reached (%d/%d). You must synthesize existing findings and complete the task directly.", t.maxCalls, t.maxCalls), nil
	}
	t.callCount++
	parentSessionID := t.parentSessionID
	parentTracker := t.parentTracker
	toolInterceptor := t.toolInterceptor
	hookRunner := t.hookRunner
	childModel := t.model
	childEffort := t.reasoningEffort
	t.mu.Unlock()

	if override := strings.TrimSpace(args.Model); override != "" {
		childModel = override
	}
	if effortOverride != "" {
		childEffort = effortOverride
	}

	// 4. Build role-gated child tool registry via CloneWithFilter
	childRegistry := t.buildChildRegistry(role)

	// 5. Setup invariant inheritance from parent tracker
	var inheritedInvariants []string
	if parentTracker != nil {
		data := parentTracker.ExportData()
		inheritedInvariants = data.Invariants
	}

	// 6. Build isolated non-interactive system prompt with inherited constraints
	subagentPrompt := t.buildSubagentSystemPrompt(role, task, inheritedInvariants)

	// 7. Scoped event handler serialized across concurrent subagents
	parentActivity := parentActivityFromContext(ctx)
	wrappedHandler := func(ev Event) {
		if t.eventHandler == nil {
			return
		}
		var out Event
		switch ev.Type {
		case EventToolCall:
			out = Event{
				Type:             ev.Type,
				Step:             ev.Step,
				Timestamp:        ev.Timestamp,
				ToolCallID:       ev.ToolCallID,
				ToolName:         ev.ToolName,
				ToolArgs:         ev.ToolArgs,
				Content:          fmt.Sprintf("  [subagent:%s] %s", role, ev.Content),
				Protocol:         ev.Protocol,
				HistoryRevision:  ev.HistoryRevision,
				ActivityID:       ev.ActivityID,
				ParentActivityID: parentActivity,
				Depth:            1,
			}
		case EventToolResult:
			out = Event{
				Type:             ev.Type,
				Step:             ev.Step,
				Timestamp:        ev.Timestamp,
				ToolCallID:       ev.ToolCallID,
				ToolName:         ev.ToolName,
				ToolResult:       ev.ToolResult,
				ToolExitCode:     ev.ToolExitCode,
				Duration:         ev.Duration,
				Content:          fmt.Sprintf("  [subagent:%s] %s", role, ev.Content),
				Protocol:         ev.Protocol,
				HistoryRevision:  ev.HistoryRevision,
				ActivityID:       ev.ActivityID,
				ParentActivityID: parentActivity,
				Depth:            1,
			}
		case EventError:
			out = Event{
				Type:      ev.Type,
				Step:      ev.Step,
				Timestamp: ev.Timestamp,
				Error:     fmt.Errorf("[subagent:%s] %w", role, ev.Error),
			}
		default:
			return
		}
		t.eventMu.Lock()
		defer t.eventMu.Unlock()
		t.eventHandler(out)
	}

	// 8. Derive child context with timeout deadline
	childCtx, cancel := context.WithTimeout(ctx, DefaultChildTimeout)
	defer cancel()

	// Wrap store writes with a shared mutex so concurrent subagents serialize DB mutations safely.
	var childStore persistence.Store
	if t.store != nil {
		childStore = &synchronizedStore{Store: t.store, mu: &t.storeMu}
	}

	// 9. Instantiate child engine with depth=1 and local context propagation
	childEngine := NewEngine(
		t.provider,
		childModel,
		maxSteps,
		childRegistry,
		nil, // No MemoryManager for subagents
		wrappedHandler,
		WithDepth(1),
		WithParentSessionID(parentSessionID),
		WithRole(role),
		WithSystemPromptOverride(subagentPrompt),
		WithInheritedInvariants(inheritedInvariants),
		WithStore(childStore),
		WithWorkspaceDir(t.workspaceDir),
		WithCompletionClient(t.compClient),
		WithReasoningEffort(childEffort),
		WithIsLocal(t.isLocal),
		WithMaxContextTokens(t.maxContextTokens),
		WithToolInterceptor(toolInterceptor),
		WithHookRunner(hookRunner),
	)

	// 10. Execute child engine inside panic isolation cushion
	var (
		summary  string
		childErr error
	)
	func() {
		defer func() {
			if r := recover(); r != nil {
				childErr = fmt.Errorf("subagent panicked: %v", r)
			}
		}()
		summary, childErr = childEngine.Run(childCtx, task)
	}()

	// 11. State & Metric Rollup (always collect tokens, even on error or timeout)
	execResult := childEngine.LastExecutionResult()
	if execResult != nil {
		t.mu.Lock()
		t.childUsage.PromptTokens += execResult.TokenUsage.PromptTokens
		t.childUsage.CompletionTokens += execResult.TokenUsage.CompletionTokens
		t.childUsage.ReasoningTokens += execResult.TokenUsage.ReasoningTokens
		t.childUsage.TotalTokens += execResult.TokenUsage.TotalTokens
		t.mu.Unlock()

		// A. Token usage billing rollup to parent session record
		if childStore != nil && parentSessionID != "" {
			_ = childStore.IncrementSessionTokens(context.Background(), parentSessionID, execResult.TokenUsage)
		}

		// B. State tracker modified files rollup for successful worker subagents
		if role == "worker" && childErr == nil && parentTracker != nil {
			for path, rec := range execResult.ModifiedFiles {
				parentTracker.RecordFileAccess(path, rec.Action)
			}
		}
	}

	if hookRunner != nil {
		subagentID := ""
		if execResult != nil {
			subagentID = execResult.SessionID
		}
		hookPayload := hooks.Payload{
			Event:      hooks.EventSubagentStop,
			SessionID:  parentSessionID,
			Cwd:        t.workspaceDir,
			SubagentID: subagentID,
			Prompt:     task,
			ToolOutput: summary,
		}
		if childErr != nil {
			hookPayload.ToolError = childErr.Error()
		}
		_ = hookRunner.Run(ctx, hooks.EventSubagentStop, hookPayload)
	}

	// 12. Handle child cancellation and timeout differentiation
	if ctx.Err() != nil {
		// Parent context was canceled (e.g. user SIGINT)
		return "", ctx.Err()
	}

	if errors.Is(childCtx.Err(), context.DeadlineExceeded) {
		return fmt.Sprintf("Status: budget_exhausted\nError: subagent exceeded execution timeout (%v)\nPartial output: %s", DefaultChildTimeout, summary), nil
	}

	if childErr != nil {
		if strings.Contains(summary, "[Subagent: budget_exhausted]") {
			return fmt.Sprintf("Status: budget_exhausted\n%s", summary), nil
		}
		return fmt.Sprintf("Status: failed\nError: %v\nOutput: %s", childErr, summary), nil
	}
	if strings.Contains(summary, "[Subagent: budget_exhausted]") {
		return fmt.Sprintf("Status: budget_exhausted\n%s", summary), nil
	}

	return fmt.Sprintf("Status: success\nRole: %s\nSummary:\n%s", role, summary), nil
}

// SetToolInterceptor propagates parent-session approval handling into child engines.
func (t *InvokeSubagentTool) SetToolInterceptor(interceptor ToolInterceptor) {
	t.mu.Lock()
	t.toolInterceptor = interceptor
	t.mu.Unlock()
}

// SetHookRunner propagates the parent lifecycle hook runner into child engines.
func (t *InvokeSubagentTool) SetHookRunner(runner *hooks.Runner) {
	t.mu.Lock()
	t.hookRunner = runner
	t.mu.Unlock()
}

// buildChildRegistry constructs a filtered tools.Registry based on the assigned role.
func (t *InvokeSubagentTool) buildChildRegistry(role string) *tools.Registry {
	if t.parentRegistry == nil {
		return tools.NewRegistry(10000)
	}

	return t.parentRegistry.CloneWithFilter(func(tool tools.Tool) bool {
		name := tool.Name()

		// Always bar recursive delegation and administrative persistence mutation
		if name == "invoke_subagent" || name == "save_memory" || name == "create_skill" || name == "manage_skill" {
			return false
		}

		// Researcher role is strictly read-only:
		// - Native read-only tools and tools declaring ReadOnly()/IsReadOnly() are allowed (no bash, write_file, edit_file)
		// - MCP tools: honor ReadOnlyHint annotations first, then fall back to verified read-only inspection verbs
		if role == "researcher" {
			if name == "read_file" || name == "list_directory" || name == "search_files" || name == "glob" || name == "load_skill" || name == "recall_sessions" {
				return true
			}
			if strings.HasPrefix(name, "mcp_") {
				return isReadOnlyMCPTool(tool)
			}
			if ro, declared := toolDeclaresReadOnly(tool); declared {
				return ro
			}
			return false
		}

		return true
	})
}

// isReadOnlyMCPTool validates whether an MCP tool is a safe read-only inspection tool.
func isReadOnlyMCPTool(tool tools.Tool) bool {
	name := tool.Name()
	// Standard built-in MCP resource inspection tools
	if name == "mcp_list_resources" || name == "mcp_read_resource" {
		return true
	}
	if !strings.HasPrefix(name, "mcp_") {
		return false
	}

	// Honor explicit MCP ReadOnlyHint annotations when provided.
	if hinted, ok := tool.(interface{ ReadOnlyHint() (bool, bool) }); ok {
		if hint, set := hinted.ReadOnlyHint(); set {
			return hint
		}
	} else if ro, declared := toolDeclaresReadOnly(tool); declared {
		return ro
	}

	trimmed := strings.TrimPrefix(name, "mcp_")

	// 1. If it implements ToolName() (e.g. mcp.ToolAdapter), use the exact MCP tool name
	actionName := ""
	if adapter, ok := tool.(interface{ ToolName() string }); ok && adapter.ToolName() != "" {
		actionName = adapter.ToolName()
	} else {
		// Fallback for tests or direct tool registrations:
		// If trimmed starts with a read-only keyword (e.g. "list_files", "read_file"), use trimmed directly
		actionName = trimmed
		if idx := strings.Index(trimmed, "_"); idx != -1 {
			prefix := trimmed[:idx]
			isVerb := false
			for _, v := range []string{"read", "list", "get", "search", "fetch", "find", "query", "inspect", "describe", "view", "show", "cat", "info", "status"} {
				if prefix == v {
					isVerb = true
					break
				}
			}
			if !isVerb {
				actionName = trimmed[idx+1:]
			}
		}
	}

	lower := strings.ToLower(actionName)

	// Block mutating actions immediately
	mutatingKeywords := []string{
		"create", "write", "edit", "update", "delete", "remove", "drop",
		"insert", "post", "put", "patch", "modify", "exec", "execute",
		"run", "apply", "set", "upload", "push", "kill", "restart",
	}
	for _, kw := range mutatingKeywords {
		if strings.Contains(lower, kw) {
			return false
		}
	}

	// Must match recognized read-only query/inspection verbs
	readOnlyKeywords := []string{
		"read", "list", "get", "search", "fetch", "find", "query",
		"inspect", "describe", "view", "show", "cat", "info", "status",
	}
	for _, kw := range readOnlyKeywords {
		if strings.Contains(lower, kw) {
			return true
		}
	}

	return false
}

// synchronizedStore serializes mutating persistence.Store writes across concurrent subagents.
type synchronizedStore struct {
	persistence.Store
	mu *sync.Mutex
}

func (s *synchronizedStore) CreateSession(ctx context.Context, session *persistence.SessionRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Store.CreateSession(ctx, session)
}

func (s *synchronizedStore) CommitTurn(ctx context.Context, turn *persistence.TurnRecord, totalSteps int, sessionUsage persistence.TokenUsage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Store.CommitTurn(ctx, turn, totalSteps, sessionUsage)
}

func (s *synchronizedStore) UpdateSessionStatus(ctx context.Context, id string, status persistence.SessionStatus, steps int, usage persistence.TokenUsage, errMsg string) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Store.UpdateSessionStatus(ctx, id, status, steps, usage, errMsg)
}

func (s *synchronizedStore) SaveSnapshot(ctx context.Context, snap *persistence.SnapshotRecord) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Store.SaveSnapshot(ctx, snap)
}

func (s *synchronizedStore) IncrementSessionTokens(ctx context.Context, sessionID string, usage persistence.TokenUsage) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.Store.IncrementSessionTokens(ctx, sessionID, usage)
}

// buildSubagentSystemPrompt constructs a concise non-interactive prompt for subagents.
func (t *InvokeSubagentTool) buildSubagentSystemPrompt(role, task string, invariants []string) string {
	var roleRules string
	if role == "researcher" {
		roleRules = "- You have read-only access. You can read files and inspect project structure, but cannot run shell commands or modify files."
	} else {
		roleRules = "- You have full development access to write code, edit files, and execute shell commands to accomplish the sub-task."
	}

	var invSection string
	if len(invariants) > 0 {
		var sb strings.Builder
		sb.WriteString("\nInherited Invariants (Strict Constraints):\n")
		for _, inv := range invariants {
			sb.WriteString(fmt.Sprintf("- %s\n", inv))
		}
		invSection = sb.String()
	}

	return fmt.Sprintf(`You are a specialized subagent operating under the supervision of a primary agent.
Your role: %s
Your assigned task: %s
%s
Operational Directives:
%s
- Focus strictly on completing the assigned task using your available tools.
- Do not use conversational filler, pleasantries, or ask clarifying questions.
- When finished, provide a concise, factual synthesis of your findings, actions taken, and touched files.
- If you encounter blockers or cannot complete the task, state the exact reason clearly.`, role, task, invSection, roleRules)
}
