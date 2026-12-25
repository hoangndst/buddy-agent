package agent

import (
	"context"
	"crypto/rand"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"time"
	"unicode/utf8"

	"github.com/hoangndst/buddy-agent/internal/agent/provider"
	"github.com/hoangndst/buddy-agent/internal/history"
	"github.com/hoangndst/buddy-agent/internal/hooks"
	"github.com/hoangndst/buddy-agent/internal/memory"
	"github.com/hoangndst/buddy-agent/internal/persistence"
	"github.com/hoangndst/buddy-agent/internal/policy"
	"github.com/hoangndst/buddy-agent/internal/tools"
	"github.com/openai/openai-go"
	"github.com/openai/openai-go/option"
)

// EngineOption configures operational parameters for the Agent Engine.
type EngineOption func(*Engine)

// ToolInterceptor authorizes a tool call and may replace its JSON arguments.
type ToolInterceptor func(ctx context.Context, tool string, args json.RawMessage) (allow bool, modifiedArgs json.RawMessage, err error)

// PostEditDiagnosticsFunc returns formatted diagnostics for recently modified workspace-relative paths.
type PostEditDiagnosticsFunc func(ctx context.Context, paths []string) string

const postEditDiagnosticsTimeout = 2 * time.Second

// ToolDeniedError reports an explicit user denial without aborting the ReAct turn.
type ToolDeniedError struct{ Reason string }

func (e *ToolDeniedError) Error() string { return e.Reason }

// WithToolInterceptor configures human authorization for tool execution.
func WithToolInterceptor(interceptor ToolInterceptor) EngineOption {
	return func(e *Engine) { e.SetToolInterceptor(interceptor) }
}

// WithPostEditDiagnostics configures a callback invoked after successful file edits
// to append LSP diagnostics directly to the tool output returned to the model.
func WithPostEditDiagnostics(fn PostEditDiagnosticsFunc) EngineOption {
	return func(e *Engine) { e.postEditDiagnostics = fn }
}

// SetPostEditDiagnostics installs the post-edit LSP diagnostics callback on this engine.
func (e *Engine) SetPostEditDiagnostics(fn PostEditDiagnosticsFunc) {
	e.postEditDiagnostics = fn
}

// WithMaxContextTokens sets the hard context token ceiling on the engine.
func WithMaxContextTokens(tokens int) EngineOption {
	return func(e *Engine) {
		if tokens > 0 {
			e.maxContextTokens = tokens
		}
	}
}

// WithWorkingTailSize sets the unpruned active turn tail size on the engine.
func WithWorkingTailSize(size int) EngineOption {
	return func(e *Engine) {
		if size > 0 {
			e.workingTailSize = size
		}
	}
}

// WithIsLocal configures whether the engine is communicating with a local LLM endpoint (e.g. Ollama).
func WithIsLocal(isLocal bool) EngineOption {
	return func(e *Engine) {
		e.isLocal = isLocal
	}
}

// WithReasoningEffort sets the reasoning effort parameter on the engine.
func WithReasoningEffort(effort string) EngineOption {
	return func(e *Engine) {
		e.reasoningEffort = effort
	}
}

// WithProviderMetadata records nonsecret provider settings for safe conversation restore.
func WithProviderMetadata(baseURL, apiType string, maxOutputChars int) EngineOption {
	return func(e *Engine) {
		e.providerBaseURL = baseURL
		e.providerAPIType = apiType
		e.maxOutputChars = maxOutputChars
	}
}

// WithStore configures persistent SQLite storage for the Agent Engine.
func WithStore(s persistence.Store) EngineOption {
	return func(e *Engine) {
		e.store = s
	}
}

// WithWorkspaceDir sets the active workspace directory for trajectory recording.
func WithWorkspaceDir(dir string) EngineOption {
	return func(e *Engine) {
		e.workspaceDir = dir
	}
}

// WithCompletionClient configures a custom completion client for memory compaction summarization.
func WithCompletionClient(client history.CompletionClient) EngineOption {
	return func(e *Engine) {
		e.compClient = client
		e.customCompClient = client != nil
	}
}

// WithDepth sets the execution depth of the engine (0 for root, 1 for subagent).
func WithDepth(depth int) EngineOption {
	return func(e *Engine) {
		e.depth = depth
	}
}

// WithParentSessionID sets the parent session ID for hierarchical persistence.
func WithParentSessionID(id string) EngineOption {
	return func(e *Engine) {
		e.parentSessionID = id
	}
}

// WithRole sets the operational role of the engine (root, researcher, worker).
func WithRole(role string) EngineOption {
	return func(e *Engine) {
		e.role = role
	}
}

// WithSystemPromptOverride configures a dedicated system prompt, bypassing MemoryManager.
func WithSystemPromptOverride(prompt string) EngineOption {
	return func(e *Engine) {
		e.systemPromptOverride = prompt
	}
}

// WithInheritedInvariants injects parent project invariants into child state tracking.
func WithInheritedInvariants(invariants []string) EngineOption {
	return func(e *Engine) {
		e.inheritedInvariants = invariants
	}
}

const (
	defaultMaxConcurrentTools  = 8
	defaultMaxContextNoteChars = 16000
)

// WithRetryPolicy configures transient LLM error retry behavior on the engine.
func WithRetryPolicy(p provider.RetryPolicy) EngineOption {
	return func(e *Engine) {
		e.retryPolicy = p
	}
}

// WithMaxConcurrentTools sets the maximum number of concurrent read-only/subagent tool executions per turn.
func WithMaxConcurrentTools(n int) EngineOption {
	return func(e *Engine) {
		if n > 0 {
			e.maxConcurrentTools = n
		}
	}
}

// WithSessionIDOverride configures an explicit session ID on the engine,
// ensuring parity between daemon session identifiers and persistence stores.
func WithSessionIDOverride(sessionID string) EngineOption {
	return func(e *Engine) {
		e.sessionIDOverride = sessionID
	}
}

// WithHookRunner attaches a deterministic lifecycle hook runner to the engine.
func WithHookRunner(runner *hooks.Runner) EngineOption {
	return func(e *Engine) {
		e.SetHookRunner(runner)
	}
}

// providerCompletionAdapter bridges a ModelProvider to history.CompletionClient.
type providerCompletionAdapter struct {
	prov  provider.ModelProvider
	model string
}

func (a *providerCompletionAdapter) CreateChatCompletion(ctx context.Context, params openai.ChatCompletionNewParams, _ ...option.RequestOption) (*openai.ChatCompletion, error) {
	model := params.Model
	if model == "" {
		model = a.model
	}
	req := provider.GenerateRequest{
		Model:    model,
		Messages: params.Messages,
	}
	resp, err := a.prov.Generate(ctx, req)
	if err != nil {
		return nil, err
	}
	return &openai.ChatCompletion{
		Choices: []openai.ChatCompletionChoice{
			{
				Message: resp.ToChatMessage(),
			},
		},
		Usage: openai.CompletionUsage{
			PromptTokens:     resp.Usage.PromptTokens,
			CompletionTokens: resp.Usage.CompletionTokens,
			TotalTokens:      resp.Usage.TotalTokens,
		},
	}, nil
}

// ExecutionResult captures post-execution metrics and state changes from an engine run.
type ExecutionResult struct {
	SessionID     string
	Status        persistence.SessionStatus
	Summary       string
	ModifiedFiles map[string]history.FileRecord
	TokenUsage    persistence.TokenUsage
}

// Engine orchestrates the ReAct loop: prompting, tool execution, and memory feedback.
type Engine struct {
	stateMu                  sync.RWMutex
	provider                 provider.ModelProvider
	compClient               history.CompletionClient
	customCompClient         bool
	model                    string
	planMode                 atomic.Bool
	acceptEdits              atomic.Bool
	activeSession            *history.Session
	activeSessionID          string
	reasoningEffort          string
	pendingImages            []provider.ImagePart
	sessionUsage             provider.Usage
	providerBaseURL          string
	providerAPIType          string
	maxOutputChars           int
	maxSteps                 int
	maxContextTokens         int
	workingTailSize          int
	maxConcurrentTools       int
	retryPolicy              provider.RetryPolicy
	isLocal                  bool
	registry                 *tools.Registry
	memoryMgr                *memory.Manager
	eventHandler             EventHandler
	policy                   policy.Policy
	permissionRules          *policy.PermissionRules
	rawToolInterceptor       ToolInterceptor
	toolInterceptor          ToolInterceptor
	thinkingBlocksByToolCall map[string][]provider.ThinkingBlock
	thoughtSigsByToolCall    map[string]string
	postEditDiagnostics      PostEditDiagnosticsFunc
	hookRunner               *hooks.Runner
	store                    persistence.Store
	workspaceDir             string
	depth                    int
	parentSessionID          string
	sessionIDOverride        string
	role                     string
	systemPromptOverride     string
	inheritedInvariants      []string
	lastExecutionResult      *ExecutionResult
	conversationCommitHook   func(func() error, []Event) error
	conversationBoundaryHook func(context.Context, string, string, *history.Session, int) error
}

// SetConversationCommitHook orders revision-advancing persistence writes with
// their associated worker events for a resident conversation.
func (e *Engine) SetConversationCommitHook(hook func(func() error, []Event) error) {
	e.conversationCommitHook = hook
}

// SetConversationBoundaryHook installs a callback run before each model request.
func (e *Engine) SetConversationBoundaryHook(hook func(context.Context, string, string, *history.Session, int) error) {
	e.conversationBoundaryHook = hook
}

// SetToolInterceptor installs the tool authorization callback on this engine and its subagent tool.
func (e *Engine) SetToolInterceptor(interceptor ToolInterceptor) {
	e.stateMu.Lock()
	e.rawToolInterceptor = interceptor
	e.stateMu.Unlock()
	interceptor = e.authorize(interceptor)
	e.toolInterceptor = interceptor
	if e.registry != nil {
		if tool, ok := e.registry.Get("invoke_subagent"); ok {
			if subagent, ok := tool.(*InvokeSubagentTool); ok {
				subagent.SetToolInterceptor(interceptor)
			}
		}
	}
}

// SetHookRunner installs the lifecycle hook runner on this engine and its subagent tool.
func (e *Engine) SetHookRunner(runner *hooks.Runner) {
	e.hookRunner = runner
	if e.registry != nil {
		if tool, ok := e.registry.Get("invoke_subagent"); ok {
			if subagent, ok := tool.(*InvokeSubagentTool); ok {
				subagent.SetHookRunner(runner)
			}
		}
	}
}

// HookRunner returns the lifecycle hook runner configured on this engine, if any.
func (e *Engine) HookRunner() *hooks.Runner {
	return e.hookRunner
}

func (e *Engine) commitAndEmit(commit func() error, events ...Event) error {
	if e.conversationCommitHook != nil {
		return e.conversationCommitHook(commit, events)
	}
	if commit != nil {
		if err := commit(); err != nil {
			return err
		}
	}
	for _, event := range events {
		e.eventHandler(event)
	}
	return nil
}

// LastExecutionResult returns the execution result from the most recent Run invocation.
func (e *Engine) LastExecutionResult() *ExecutionResult {
	return e.lastExecutionResult
}

// Registry returns the tool registry configured for this engine.
func (e *Engine) Registry() *tools.Registry {
	return e.registry
}

// WorkingTailSize returns the configured unpruned active turn tail size.
func (e *Engine) WorkingTailSize() int {
	return e.workingTailSize
}

// ProviderBaseURL returns the configured endpoint without credentials.
func (e *Engine) ProviderBaseURL() string {
	e.stateMu.RLock()
	defer e.stateMu.RUnlock()
	return e.providerBaseURL
}

// ProviderAPIType returns the configured provider protocol.
func (e *Engine) ProviderAPIType() string {
	e.stateMu.RLock()
	defer e.stateMu.RUnlock()
	return e.providerAPIType
}

// ReasoningEffort returns the configured model reasoning effort.
func (e *Engine) ReasoningEffort() string {
	e.stateMu.RLock()
	defer e.stateMu.RUnlock()
	return e.reasoningEffort
}

// SetReasoningEffort updates the active reasoning effort thread-safely for subsequent LLM calls.
// Allowed values are "", "none", "low", "medium", and "high".
func (e *Engine) SetReasoningEffort(effort string) error {
	normalized := strings.ToLower(strings.TrimSpace(effort))
	switch normalized {
	case "", "none", "low", "medium", "high":
	default:
		return fmt.Errorf("invalid reasoning effort %q: must be one of \"\", \"none\", \"low\", \"medium\", \"high\"", effort)
	}
	e.stateMu.Lock()
	e.reasoningEffort = normalized
	e.stateMu.Unlock()
	return nil
}

// AttachImages queues image attachments to be included with the next user message sent to the provider.
func (e *Engine) AttachImages(images []provider.ImagePart) {
	if len(images) == 0 {
		return
	}
	cp := make([]provider.ImagePart, len(images))
	copy(cp, images)
	e.stateMu.Lock()
	e.pendingImages = append(e.pendingImages, cp...)
	e.stateMu.Unlock()
}

func (e *Engine) consumePendingImages() []provider.ImagePart {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	if len(e.pendingImages) == 0 {
		return nil
	}
	imgs := e.pendingImages
	e.pendingImages = nil
	return imgs
}

// SessionUsage returns cumulative thread-safe token usage across turns for this engine.
func (e *Engine) SessionUsage() provider.Usage {
	e.stateMu.RLock()
	defer e.stateMu.RUnlock()
	return e.sessionUsage
}

func (e *Engine) addSessionUsage(u provider.TokenUsage) {
	e.stateMu.Lock()
	e.sessionUsage.PromptTokens += u.PromptTokens
	e.sessionUsage.CompletionTokens += u.CompletionTokens
	e.sessionUsage.ReasoningTokens += u.ReasoningTokens
	e.sessionUsage.CacheReadTokens += u.CacheReadTokens
	e.sessionUsage.CacheWriteTokens += u.CacheWriteTokens
	e.sessionUsage.TotalTokens += u.TotalTokens
	e.stateMu.Unlock()
}

// MaxContextTokens returns the engine's configured context limit.
func (e *Engine) MaxContextTokens() int { return e.maxContextTokens }

// MaxOutputChars returns the configured tool output limit.
func (e *Engine) MaxOutputChars() int { return e.maxOutputChars }

// PersistenceStore returns the store configured for this engine, if any.
// Conversation runtimes use the same store as the engine so transcript writes
// and turn execution share one persistence boundary.
func (e *Engine) PersistenceStore() persistence.Store {
	return e.store
}

// WorkspaceDir returns the workspace configured for this engine.
func (e *Engine) WorkspaceDir() string {
	return e.workspaceDir
}

// ModelName returns the provider model configured for this engine.
func (e *Engine) ModelName() string {
	e.stateMu.RLock()
	defer e.stateMu.RUnlock()
	return e.model
}

// SetModelProvider swaps the active model provider and/or model name safely between turns.
func (e *Engine) SetModelProvider(p provider.ModelProvider, modelName string) {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	e.setModelProviderLocked(p, modelName)
}

// SetModelProviderWithConfig swaps the active model provider, model name, API type,
// and base URL metadata safely between turns so switching between protocols (e.g.
// Anthropic -> OpenAI) keeps provider metadata consistent.
func (e *Engine) SetModelProviderWithConfig(p provider.ModelProvider, modelName, apiType, baseURL string) {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	e.setModelProviderLocked(p, modelName)
	e.providerAPIType = strings.TrimSpace(apiType)
	e.providerBaseURL = strings.TrimSpace(baseURL)
}

func (e *Engine) setModelProviderLocked(p provider.ModelProvider, modelName string) {
	if trimmed := strings.TrimSpace(modelName); trimmed != "" {
		e.model = trimmed
	}
	if p != nil {
		e.provider = p
		if !e.customCompClient {
			if comp, ok := p.(history.CompletionClient); ok {
				e.compClient = comp
			} else {
				e.compClient = &providerCompletionAdapter{prov: p, model: e.model}
			}
		}
	} else if !e.customCompClient {
		if adapter, ok := e.compClient.(*providerCompletionAdapter); ok {
			e.compClient = &providerCompletionAdapter{prov: adapter.prov, model: e.model}
		}
	}
}

// SetPlanMode enables or disables read-only plan mode mid-conversation.
// When enabled, non-read-only tool calls are cleanly blocked and reported back to the model.
func (e *Engine) SetPlanMode(enabled bool) {
	e.planMode.Store(enabled)
}

// PlanMode reports whether read-only plan mode is currently active.
func (e *Engine) PlanMode() bool {
	return e.planMode.Load()
}

// SetAcceptEdits enables or disables auto-approval of workspace edit tools
// (edit_file, write_file, apply_patch) while keeping bash and other tools gated.
func (e *Engine) SetAcceptEdits(enabled bool) {
	e.acceptEdits.Store(enabled)
}

// AcceptEdits reports whether workspace edit auto-approval is currently active.
func (e *Engine) AcceptEdits() bool {
	return e.acceptEdits.Load()
}

// SideQuestion answers a brief ephemeral question using a snapshot of the current
// conversation context without mutating history.Session or SQLite persistence.
func (e *Engine) SideQuestion(ctx context.Context, question string) (string, error) {
	q := strings.TrimSpace(question)
	if q == "" {
		return "", errors.New("question cannot be empty")
	}
	e.stateMu.RLock()
	session := e.activeSession
	prov := e.provider
	model := e.model
	effort := e.reasoningEffort
	maxCtx := e.maxContextTokens
	isLocal := e.isLocal
	e.stateMu.RUnlock()

	if prov == nil {
		return "", errors.New("no model provider configured for side question")
	}

	var msgs []openai.ChatCompletionMessageParamUnion
	if session != nil {
		compiled := session.CompileMessages()
		msgs = make([]openai.ChatCompletionMessageParamUnion, len(compiled), len(compiled)+1)
		copy(msgs, compiled)
		maxCtx = session.MaxContextTokens()
	} else if sysPrompt, err := e.currentSystemPrompt(); err == nil && sysPrompt != "" {
		msgs = append(msgs, openai.SystemMessage(sysPrompt))
	}
	msgs = append(msgs, openai.UserMessage(
		"[Ephemeral /btw side question — answer concisely in plain text without calling any tools or modifying any state.]\n\n"+q,
	))

	req := provider.GenerateRequest{
		Model:           model,
		Messages:        msgs,
		Tools:           nil,
		ReasoningEffort: effort,
		IsLocal:         isLocal,
		LocalNumCtx:     maxCtx,
	}
	resp, err := e.callProviderNonStreamingWithRetry(ctx, req)
	if err != nil {
		return "", fmt.Errorf("side question failed: %w", err)
	}
	return strings.TrimSpace(resp.Content), nil
}

// SetActiveSession binds the active history session and session ID for mid-conversation control APIs.
func (e *Engine) SetActiveSession(sessionID string, session *history.Session) {
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	e.activeSessionID = sessionID
	e.activeSession = session
}

// ActiveSession returns the currently bound history session, if any.
func (e *Engine) ActiveSession() *history.Session {
	e.stateMu.RLock()
	defer e.stateMu.RUnlock()
	return e.activeSession
}

func (e *Engine) currentProviderAndModel() (provider.ModelProvider, string, history.CompletionClient) {
	e.stateMu.RLock()
	defer e.stateMu.RUnlock()
	return e.provider, e.model, e.compClient
}

// ContextBreakdown returns real-time token usage metrics from the active history session.
func (e *Engine) ContextBreakdown() ContextBreakdown {
	e.stateMu.RLock()
	session := e.activeSession
	maxCtx := e.maxContextTokens
	e.stateMu.RUnlock()

	if session == nil {
		sysTokens := 0
		if sysPrompt, err := e.currentSystemPrompt(); err == nil {
			sysTokens = history.EstimateContent(sysPrompt)
		}
		var pct float64
		if maxCtx > 0 && sysTokens > 0 {
			pct = float64(sysTokens) / float64(maxCtx) * 100.0
		}
		return ContextBreakdown{
			SystemTokens:     sysTokens,
			TotalTokens:      sysTokens,
			MaxContextTokens: maxCtx,
			UsagePercent:     pct,
			HasActiveSession: false,
		}
	}

	msgs := session.CompileMessages()
	maxCtx = session.MaxContextTokens()
	totalTokens := session.CurrentTokens()
	blockCount := session.BlockCount()
	compactedStep := session.LastCompactedStep()

	idx := 0
	systemTokens := 0
	if idx < len(msgs) && msgs[idx].OfSystem != nil && msgs[idx].OfSystem.Content.OfString.Valid() {
		systemTokens = history.EstimateContent(msgs[idx].OfSystem.Content.OfString.Value)
		idx++
	}

	episodicTokens := 0
	tracker := session.Tracker()
	hasEpisodic := session.EpisodicNarrative() != "" || (tracker != nil && tracker.HasDynamicUpdates())
	if hasEpisodic && idx < len(msgs) && msgs[idx].OfUser != nil && msgs[idx].OfUser.Content.OfString.Valid() {
		episodicTokens = history.EstimateContent(msgs[idx].OfUser.Content.OfString.Value)
		idx++
	}

	workingTailTokens := 0
	assistantTurns := 0
	for ; idx < len(msgs); idx++ {
		workingTailTokens += estimateCompiledMessageTokens(msgs[idx])
		if msgs[idx].OfAssistant != nil {
			assistantTurns++
		}
	}

	var usagePct float64
	if maxCtx > 0 {
		usagePct = float64(totalTokens) / float64(maxCtx) * 100.0
	}

	return ContextBreakdown{
		SystemTokens:      systemTokens,
		EpisodicTokens:    episodicTokens,
		WorkingTailTokens: workingTailTokens,
		TotalTokens:       totalTokens,
		MaxContextTokens:  maxCtx,
		UsagePercent:      usagePct,
		BlockCount:        blockCount,
		TurnCount:         compactedStep + assistantTurns,
		CompactedStep:     compactedStep,
		HasActiveSession:  true,
	}
}

func estimateCompiledMessageTokens(msg openai.ChatCompletionMessageParamUnion) int {
	total := history.MessageFramingOverhead
	switch {
	case msg.OfSystem != nil:
		if msg.OfSystem.Content.OfString.Valid() {
			total += history.EstimateContent(msg.OfSystem.Content.OfString.Value)
		}
	case msg.OfDeveloper != nil:
		if msg.OfDeveloper.Content.OfString.Valid() {
			total += history.EstimateContent(msg.OfDeveloper.Content.OfString.Value)
		}
	case msg.OfUser != nil:
		if msg.OfUser.Content.OfString.Valid() {
			total += history.EstimateContent(msg.OfUser.Content.OfString.Value)
		}
	case msg.OfAssistant != nil:
		if msg.OfAssistant.Content.OfString.Valid() {
			total += history.EstimateContent(msg.OfAssistant.Content.OfString.Value)
		}
		for _, tc := range msg.OfAssistant.ToolCalls {
			total += history.EstimateContent(tc.Function.Name)
			total += history.EstimateContent(tc.Function.Arguments)
			total += history.ToolCallOverhead
		}
	case msg.OfTool != nil:
		if msg.OfTool.Content.OfString.Valid() {
			total += history.EstimateContent(msg.OfTool.Content.OfString.Value)
		}
	}
	return total
}

// ForceCompact triggers immediate compaction on the active history session
// and persists the updated episodic snapshot if a store is configured.
func (e *Engine) ForceCompact(ctx context.Context) (beforeTokens, afterTokens int, err error) {
	return e.ForceCompactWithInstructions(ctx, "")
}

// ForceCompactWithInstructions triggers immediate compaction on the active history session
// with optional focus instructions and persists the updated episodic snapshot if a store is configured.
func (e *Engine) ForceCompactWithInstructions(ctx context.Context, instructions string) (beforeTokens, afterTokens int, err error) {
	e.stateMu.RLock()
	session := e.activeSession
	sessionID := e.activeSessionID
	compClient := e.compClient
	model := e.model
	e.stateMu.RUnlock()

	if session == nil {
		return 0, 0, errors.New("no active session to compact")
	}

	beforeTokens = session.CurrentTokens()
	if e.hookRunner != nil && e.depth == 0 {
		_ = e.hookRunner.Run(ctx, hooks.EventPreCompact, hooks.Payload{
			Event:     hooks.EventPreCompact,
			SessionID: sessionID,
			Cwd:       e.workspaceDir,
			Extra: map[string]any{
				"before_tokens": beforeTokens,
				"instructions":  strings.TrimSpace(instructions),
				"trigger":       "manual",
			},
		})
	}
	e.eventHandler(Event{Type: EventCompactionStart, Timestamp: time.Now()})

	err = session.ForceCompactionWithInstructions(ctx, compClient, model, instructions)
	afterTokens = session.CurrentTokens()
	if err != nil {
		if errors.Is(err, history.ErrContextExhausted) {
			e.eventHandler(Event{Type: EventContextExhausted, Timestamp: time.Now(), Error: err})
			e.emitNotification(ctx, sessionID, fmt.Sprintf("Context exhausted during compaction: %v", err))
		}
		return beforeTokens, afterTokens, err
	}

	e.eventHandler(Event{Type: EventCompactionDone, Timestamp: time.Now()})
	e.emitNotification(ctx, sessionID, fmt.Sprintf("Compacted context from %d to %d tokens", beforeTokens, afterTokens))
	if e.store != nil && sessionID != "" && session.EpisodicNarrative() != "" {
		narrative, trackerJSON, currentTokens := session.ExtractSnapshot()
		snapRec := &persistence.SnapshotRecord{
			SessionID:          sessionID,
			StepNumber:         session.LastCompactedStep(),
			DistilledNarrative: narrative,
			StateTrackerJSON:   trackerJSON,
			CurrentTokens:      currentTokens,
			CreatedAt:          time.Now().UTC(),
		}
		if saveErr := e.commitAndEmit(func() error { return e.store.SaveSnapshot(ctx, snapRec) }, Event{
			Type: EventSnapshotCommitted, Step: snapRec.StepNumber, Timestamp: time.Now(),
		}); saveErr != nil {
			return beforeTokens, afterTokens, fmt.Errorf("persist compacted snapshot: %w", saveErr)
		}
	}

	return beforeTokens, afterTokens, nil
}

// InjectContextNote appends a bounded user/shell context note into the active
// conversation history (for example, output from a local !cmd shell-out).
func (e *Engine) InjectContextNote(ctx context.Context, note string) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	note = strings.TrimSpace(note)
	if note == "" {
		return errors.New("context note cannot be empty")
	}

	maxChars := e.maxOutputChars
	if maxChars <= 0 {
		maxChars = defaultMaxContextNoteChars
	}
	note = truncateRunes(note, maxChars, "\n[context note truncated]")

	e.stateMu.RLock()
	session := e.activeSession
	e.stateMu.RUnlock()

	if session == nil {
		return errors.New("no active session for context note")
	}
	return session.AppendUserPrompt(note)
}

func truncateRunes(s string, maxRunes int, suffix string) string {
	if maxRunes <= 0 || utf8.RuneCountInString(s) <= maxRunes {
		return s
	}
	runes := []rune(s)
	return string(runes[:maxRunes]) + suffix
}

// MaxSteps returns the per-turn step budget configured for this engine.
func (e *Engine) MaxSteps() int {
	return e.maxSteps
}

// NewEngine creates a new Agent Engine.
func NewEngine(
	prov provider.ModelProvider,
	model string,
	maxSteps int,
	reg *tools.Registry,
	mem *memory.Manager,
	handler EventHandler,
	opts ...EngineOption,
) *Engine {
	if maxSteps < 0 {
		maxSteps = 30
	}
	if handler == nil {
		handler = func(Event) {}
	}
	e := &Engine{
		provider:           prov,
		model:              model,
		maxSteps:           maxSteps,
		maxContextTokens:   64000,
		workingTailSize:    5,
		maxConcurrentTools: defaultMaxConcurrentTools,
		retryPolicy:        provider.DefaultRetryPolicy(),
		isLocal:            false,
		registry:           reg,
		memoryMgr:          mem,
		eventHandler:       handler,
	}
	for _, opt := range opts {
		opt(e)
	}
	if e.compClient == nil {
		if comp, ok := prov.(history.CompletionClient); ok {
			e.compClient = comp
		} else {
			e.compClient = &providerCompletionAdapter{prov: e.provider, model: e.model}
		}
	}
	return e
}

// Run executes a multi-step task to completion or until max steps are exhausted.
func (e *Engine) Run(ctx context.Context, task string) (string, error) {
	if task == "" {
		return "", errors.New("task cannot be empty")
	}
	e.lastExecutionResult = nil

	session, err := e.NewHistorySession(task)
	if err != nil {
		return "", err
	}

	sessionID := generateSessionID()
	if e.sessionIDOverride != "" {
		sessionID = e.sessionIDOverride
	}
	e.SetActiveSession(sessionID, session)
	if e.registry != nil {
		if t, ok := e.registry.Get("invoke_subagent"); ok {
			if subTool, ok := t.(*InvokeSubagentTool); ok {
				subTool.SetParentSessionID(sessionID)
				subTool.SetParentTracker(session.Tracker())
				subTool.SetHookRunner(e.hookRunner)
				subTool.Reset()
			}
		}
	}
	if e.hookRunner != nil && e.depth == 0 {
		_ = e.hookRunner.Run(ctx, hooks.EventSessionStart, hooks.Payload{
			Event:     hooks.EventSessionStart,
			SessionID: sessionID,
			Cwd:       e.workspaceDir,
			Prompt:    task,
		})
		defer func() {
			status := string(persistence.StatusFailed)
			if e.lastExecutionResult != nil && e.lastExecutionResult.Status != "" {
				status = string(e.lastExecutionResult.Status)
			}
			_ = e.hookRunner.Run(context.WithoutCancel(ctx), hooks.EventSessionEnd, hooks.Payload{
				Event:     hooks.EventSessionEnd,
				SessionID: sessionID,
				Cwd:       e.workspaceDir,
				Prompt:    task,
				Extra:     map[string]any{"status": status},
			})
		}()
		promptRes := e.hookRunner.Run(ctx, hooks.EventUserPromptSubmit, hooks.Payload{
			Event:     hooks.EventUserPromptSubmit,
			SessionID: sessionID,
			Cwd:       e.workspaceDir,
			Prompt:    task,
		})
		if promptRes.Blocked {
			err := fmt.Errorf("prompt blocked by UserPromptSubmit hook: %s", promptRes.Feedback)
			e.eventHandler(Event{Type: EventError, Step: 0, Error: err})
			return "", err
		}
	}
	_, activeModel, activeCompClient := e.currentProviderAndModel()
	if e.store != nil {
		role := e.role
		if role == "" {
			if e.depth == 0 {
				role = "root"
			} else {
				role = "subagent"
			}
		}
		sessRec := &persistence.SessionRecord{
			ID:         sessionID,
			CreatedAt:  time.Now().UTC(),
			UpdatedAt:  time.Now().UTC(),
			Status:     persistence.StatusRunning,
			Task:       task,
			Model:      activeModel,
			WorkingDir: e.workspaceDir,
			MaxSteps:   e.maxSteps,
			TotalSteps: 0,
			Role:       role,
			Depth:      e.depth,
		}
		if e.parentSessionID != "" {
			sessRec.ParentSessionID = &e.parentSessionID
		}
		_ = e.store.CreateSession(context.Background(), sessRec)
	}

	// Guard against oversized initial task or system prompt exceeding context ceiling
	if err := session.EnsureWatermarks(ctx, activeCompClient, activeModel); err != nil {
		if errors.Is(err, history.ErrContextExhausted) {
			e.eventHandler(Event{Type: EventContextExhausted, Step: 0, Error: err})
			if e.store != nil {
				_ = e.store.UpdateSessionStatus(context.Background(), sessionID, persistence.StatusFailed, 0, persistence.TokenUsage{}, err.Error())
			}
			return "", err
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			if e.store != nil {
				_ = e.store.UpdateSessionStatus(context.Background(), sessionID, persistence.StatusInterrupted, 0, persistence.TokenUsage{}, "Process interrupted by signal or user")
			}
			return "", err
		}
		e.eventHandler(Event{Type: EventError, Step: 0, Error: err})
		if e.store != nil {
			_ = e.store.UpdateSessionStatus(context.Background(), sessionID, persistence.StatusFailed, 0, persistence.TokenUsage{}, err.Error())
		}
		return "", fmt.Errorf("initial context validation failed: %w", err)
	}

	return e.executeLoop(ctx, sessionID, "", session, 1, e.maxSteps, persistence.TokenUsage{})
}

// NewHistorySession creates an in-memory history with the engine's current system prompt and limits.
func (e *Engine) NewHistorySession(rootPrompt string) (*history.Session, error) {
	if rootPrompt == "" {
		return nil, errors.New("root prompt cannot be empty")
	}
	systemPrompt, err := e.currentSystemPrompt()
	if err != nil {
		return nil, err
	}
	session := history.NewSession(
		systemPrompt,
		rootPrompt,
		history.WithMaxContextTokens(e.maxContextTokens),
		history.WithWorkingTailSize(e.workingTailSize),
	)
	for _, invariant := range e.inheritedInvariants {
		session.Tracker().AddInvariant(invariant)
	}
	return session, nil
}

func (e *Engine) currentSystemPrompt() (string, error) {
	var systemPrompt string
	if e.systemPromptOverride != "" {
		systemPrompt = e.systemPromptOverride
	} else if e.memoryMgr != nil {
		var err error
		systemPrompt, err = e.memoryMgr.LoadSystemPrompt()
		if err != nil {
			return "", fmt.Errorf("failed to load system prompt: %w", err)
		}
	}
	return systemPrompt, nil
}

// RunConversationTurn executes one user-facing turn against an existing conversation history.
// Step numbers remain global to the persisted session while the step budget resets for this turn.
func (e *Engine) RunConversationTurn(
	ctx context.Context,
	sessionID, conversationTurnID string,
	session *history.Session,
	startStep, stepBudget int,
	initialUsage persistence.TokenUsage,
) (string, error) {
	if sessionID == "" || conversationTurnID == "" || session == nil {
		return "", errors.New("conversation turn requires session ID, turn ID, and history")
	}
	if startStep <= 0 {
		startStep = 1
	}
	if stepBudget <= 0 {
		stepBudget = e.maxSteps
	}
	e.lastExecutionResult = nil
	e.SetActiveSession(sessionID, session)
	if e.memoryMgr != nil && e.systemPromptOverride == "" {
		prompt, err := e.memoryMgr.LoadSystemPrompt()
		if err != nil {
			return "", fmt.Errorf("failed to refresh system prompt: %w", err)
		}
		session.ReloadSystemAnchor(prompt)
	}
	if e.registry != nil {
		if tool, ok := e.registry.Get("invoke_subagent"); ok {
			if subTool, ok := tool.(*InvokeSubagentTool); ok {
				subTool.SetParentSessionID(sessionID)
				subTool.SetParentTracker(session.Tracker())
				subTool.SetHookRunner(e.hookRunner)
				subTool.Reset()
			}
		}
	}
	if e.hookRunner != nil && e.depth == 0 {
		prompt := lastUserPrompt(session)
		if startStep == 1 {
			_ = e.hookRunner.Run(ctx, hooks.EventSessionStart, hooks.Payload{
				Event:     hooks.EventSessionStart,
				SessionID: sessionID,
				Cwd:       e.workspaceDir,
				Prompt:    prompt,
			})
		}
		promptRes := e.hookRunner.Run(ctx, hooks.EventUserPromptSubmit, hooks.Payload{
			Event:     hooks.EventUserPromptSubmit,
			SessionID: sessionID,
			Cwd:       e.workspaceDir,
			Prompt:    prompt,
		})
		if promptRes.Blocked {
			err := fmt.Errorf("prompt blocked by UserPromptSubmit hook: %s", promptRes.Feedback)
			e.eventHandler(Event{Type: EventError, Step: startStep, Error: err})
			return "", err
		}
	}
	if e.store != nil {
		if err := e.store.UpdateSessionStatus(ctx, sessionID, persistence.StatusRunning, startStep-1, initialUsage, ""); err != nil {
			return "", fmt.Errorf("failed to mark conversation active: %w", err)
		}
	}
	_, activeModel, activeCompClient := e.currentProviderAndModel()
	if err := session.EnsureWatermarks(ctx, activeCompClient, activeModel); err != nil {
		if e.store != nil {
			status := persistence.StatusFailed
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				status = persistence.StatusInterrupted
			}
			_ = e.store.UpdateSessionStatus(context.Background(), sessionID, status, startStep-1, initialUsage, err.Error())
		}
		return "", err
	}
	return e.executeLoop(ctx, sessionID, conversationTurnID, session, startStep, lastStep(startStep, stepBudget), initialUsage)
}

// Resume restores an interrupted or failed session from persistence and continues execution.
func (e *Engine) Resume(ctx context.Context, sessionID string, maxStepsOverride int) (string, error) {
	if e.store == nil {
		return "", errors.New("persistence store is required to resume session")
	}

	sessionRec, err := e.store.GetSession(ctx, sessionID)
	if err != nil {
		return "", fmt.Errorf("failed to load session %q: %w", sessionID, err)
	}
	if sessionRec.InteractionKind == persistence.InteractionConversation {
		return "", fmt.Errorf("session %q is a conversation; resume it with the conversation interface", sessionID)
	}

	if sessionRec.Status == persistence.StatusCompleted {
		return "", persistence.ErrSessionCompleted
	}

	if sessionRec.Depth > 0 || (sessionRec.ParentSessionID != nil && *sessionRec.ParentSessionID != "") {
		return "", fmt.Errorf("cannot directly resume child subagent session %q (depth=%d, role=%q)", sessionID, sessionRec.Depth, sessionRec.Role)
	}

	activeDir := e.workspaceDir
	if activeDir == "" {
		activeDir = "."
	}
	recordedDir := sessionRec.WorkingDir
	if recordedDir == "" {
		recordedDir = "."
	}
	cleanCurrent, err1 := filepath.Abs(filepath.Clean(activeDir))
	cleanRecorded, err2 := filepath.Abs(filepath.Clean(recordedDir))
	if err1 == nil && err2 == nil && cleanCurrent != cleanRecorded {
		return "", fmt.Errorf("cannot resume session %q: working directory mismatch (session: %s, active workspace: %s)",
			sessionID, sessionRec.WorkingDir, activeDir)
	}

	// 1. Build initial system prompt
	systemPrompt, err := e.memoryMgr.LoadSystemPrompt()
	if err != nil {
		return "", fmt.Errorf("failed to load system prompt: %w", err)
	}

	// 2. Fetch latest snapshot
	snap, err := e.store.GetLatestSnapshot(ctx, sessionRec.ID)
	if err != nil {
		return "", fmt.Errorf("failed to fetch snapshot: %w", err)
	}

	compactedStep := 0
	narrative := ""
	var tracker *history.StateTracker
	if snap != nil {
		compactedStep = snap.StepNumber
		narrative = snap.DistilledNarrative
		if snap.StateTrackerJSON != "" {
			var trackerData history.StateTrackerData
			if err := json.Unmarshal([]byte(snap.StateTrackerJSON), &trackerData); err == nil {
				tracker = history.RestoreStateTracker(trackerData)
			}
		}
	}
	if tracker == nil {
		tracker = history.NewStateTracker(sessionRec.Task, nil)
	}

	// 3. Fetch trailing turns after compactedStep
	turnRecords, err := e.store.GetTurnsAfterStep(ctx, sessionRec.ID, compactedStep)
	if err != nil {
		return "", fmt.Errorf("failed to fetch trailing turns: %w", err)
	}

	trailingBlocks := make([]history.TurnBlock, len(turnRecords))
	for i, tr := range turnRecords {
		trailingBlocks[i] = mapTurnRecordToBlock(tr)
		for _, tc := range tr.ToolCalls {
			if tc.ExitCode == 0 {
				for _, path := range extractModifiedToolPaths(e.workspaceDir, tc.Name, json.RawMessage(tc.Args)) {
					tracker.RecordFileAccess(path, "modified")
				}
			}
			if tc.ExitCode != 0 {
				tracker.RecordError(fmt.Sprintf("%s: %s", tc.Name, tc.Result))
			}
		}
	}

	restoredState := history.RestoredState{
		SessionID:         sessionRec.ID,
		Task:              sessionRec.Task,
		SystemAnchor:      systemPrompt,
		CompactedStep:     compactedStep,
		EpisodicNarrative: narrative,
		StateTracker:      tracker,
		TrailingTurns:     trailingBlocks,
	}

	session, err := history.RestoreSession(
		restoredState,
		history.WithMaxContextTokens(e.maxContextTokens),
		history.WithWorkingTailSize(e.workingTailSize),
	)
	if err != nil {
		return "", fmt.Errorf("failed to restore history session: %w", err)
	}
	e.SetActiveSession(sessionRec.ID, session)

	if e.registry != nil {
		if t, ok := e.registry.Get("invoke_subagent"); ok {
			if subTool, ok := t.(*InvokeSubagentTool); ok {
				subTool.SetParentSessionID(sessionRec.ID)
				subTool.SetParentTracker(session.Tracker())
				subTool.Reset()
				if e.store != nil {
					if children, err := e.store.GetChildSessions(ctx, sessionRec.ID); err == nil {
						subTool.SetCallCount(len(children))
					}
				}
			}
		}
	}

	maxStep := 0
	allTurns, _ := e.store.GetAllTurns(ctx, sessionRec.ID)
	for _, t := range allTurns {
		if t.StepNumber > maxStep {
			maxStep = t.StepNumber
		}
	}
	startStep := maxStep + 1

	totalMaxSteps := sessionRec.MaxSteps
	if maxStepsOverride > 0 {
		totalMaxSteps = lastStep(startStep, maxStepsOverride)
	} else if totalMaxSteps > 0 && startStep > totalMaxSteps {
		totalMaxSteps = startStep + 10
	}

	_ = e.store.UpdateSessionStatus(ctx, sessionRec.ID, persistence.StatusRunning, startStep-1, sessionRec.TokenUsage, "")

	// Guard against oversized restored history exceeding context ceiling
	_, activeModel, activeCompClient := e.currentProviderAndModel()
	if err := session.EnsureWatermarks(ctx, activeCompClient, activeModel); err != nil {
		if errors.Is(err, history.ErrContextExhausted) {
			e.eventHandler(Event{Type: EventContextExhausted, Step: startStep - 1, Error: err})
			if e.store != nil {
				_ = e.store.UpdateSessionStatus(context.Background(), sessionRec.ID, persistence.StatusFailed, startStep-1, sessionRec.TokenUsage, err.Error())
			}
			return "", err
		}
		if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
			if e.store != nil {
				_ = e.store.UpdateSessionStatus(context.Background(), sessionRec.ID, persistence.StatusInterrupted, startStep-1, sessionRec.TokenUsage, "Process interrupted by signal or user")
			}
			return "", err
		}
		e.eventHandler(Event{Type: EventError, Step: startStep - 1, Error: err})
		if e.store != nil {
			_ = e.store.UpdateSessionStatus(context.Background(), sessionRec.ID, persistence.StatusFailed, startStep-1, sessionRec.TokenUsage, err.Error())
		}
		return "", fmt.Errorf("resumed context validation failed: %w", err)
	}

	return e.executeLoop(ctx, sessionRec.ID, "", session, startStep, totalMaxSteps, sessionRec.TokenUsage)
}

// A zero budget has no end step, even when continuing a saved conversation.
func lastStep(start, budget int) int {
	if budget == 0 {
		return 0
	}
	if budget > math.MaxInt-(start-1) {
		return math.MaxInt
	}
	return start - 1 + budget
}

func (e *Engine) executeLoop(
	ctx context.Context,
	sessionID string,
	conversationTurnID string,
	session *history.Session,
	startStep, totalMaxSteps int,
	initialUsage persistence.TokenUsage,
) (string, error) {
	const maxTurnRetries = 2
	cumulativeUsage := initialUsage

	getBillingUsage := func() persistence.TokenUsage {
		usage := cumulativeUsage
		if e.registry != nil {
			if t, ok := e.registry.Get("invoke_subagent"); ok {
				if subTool, ok := t.(*InvokeSubagentTool); ok {
					cUsage := subTool.ChildUsage()
					usage.PromptTokens += cUsage.PromptTokens
					usage.CompletionTokens += cUsage.CompletionTokens
					usage.ReasoningTokens += cUsage.ReasoningTokens
					usage.CacheReadTokens += cUsage.CacheReadTokens
					usage.CacheWriteTokens += cUsage.CacheWriteTokens
					usage.TotalTokens += cUsage.TotalTokens
				}
			}
		}
		return usage
	}

	defer func() {
		if e.lastExecutionResult == nil {
			e.lastExecutionResult = &ExecutionResult{
				SessionID:     sessionID,
				Status:        persistence.StatusFailed,
				ModifiedFiles: session.Tracker().ExportData().ModifiedFiles,
				TokenUsage:    getBillingUsage(),
			}
		}
	}()

	var guard stallGuard
	for step := startStep; totalMaxSteps == 0 || step <= totalMaxSteps; step++ {
		session.SetCurrentStep(step)
		select {
		case <-ctx.Done():
			if e.store != nil && sessionID != "" {
				shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				defer cancel()
				_ = e.store.UpdateSessionStatus(shutdownCtx, sessionID, persistence.StatusInterrupted, step-1, getBillingUsage(), "Process interrupted by signal or user")
			}
			return "", ctx.Err()
		default:
		}

		stepStartTime := time.Now()
		e.eventHandler(Event{Type: EventStepStart, Step: step, Timestamp: stepStartTime})

		var genResp *provider.GenerateResponse
		var completionErr error

		// Bounded reactive recovery completion loop
		turnImages := e.consumePendingImages()
		for retry := 0; retry <= maxTurnRetries; retry++ {
			if e.conversationBoundaryHook != nil {
				if err := e.conversationBoundaryHook(ctx, sessionID, conversationTurnID, session, step); err != nil {
					return "", err
				}
			}
			_, activeModel, activeCompClient := e.currentProviderAndModel()
			thinkingBlocks, thoughtSigs := e.snapshotThinkingMetadata()
			genReq := provider.GenerateRequest{
				Model:                       activeModel,
				Messages:                    session.CompileMessages(),
				PendingImages:               turnImages,
				Tools:                       e.registry.Tools(),
				ReasoningEffort:             e.ReasoningEffort(),
				IsLocal:                     e.isLocal,
				LocalNumCtx:                 session.MaxContextTokens(),
				ThinkingBlocksByToolCall:    thinkingBlocks,
				ThoughtSignaturesByToolCall: thoughtSigs,
			}

			startCall := time.Now()
			resp, err := e.callProviderWithRetry(ctx, step, genReq)
			callDuration := time.Since(startCall)

			if err == nil {
				if resp.Usage.PromptTokens > 0 {
					session.CalibrateUsage(resp.Usage.PromptTokens)
				}
				cumulativeUsage.PromptTokens += resp.Usage.PromptTokens
				cumulativeUsage.CompletionTokens += resp.Usage.CompletionTokens
				cumulativeUsage.ReasoningTokens += resp.Usage.ReasoningTokens
				cumulativeUsage.CacheReadTokens += resp.Usage.CacheReadTokens
				cumulativeUsage.CacheWriteTokens += resp.Usage.CacheWriteTokens
				cumulativeUsage.TotalTokens += resp.Usage.TotalTokens
				e.addSessionUsage(resp.Usage)
				genResp = resp
				completionErr = nil
				break
			}

			completionErr = err
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				if e.store != nil && sessionID != "" {
					status := persistence.StatusInterrupted
					errMsg := "Process interrupted by signal or user"
					if errors.Is(ctx.Err(), context.DeadlineExceeded) {
						status = persistence.StatusFailed
						errMsg = "Execution timeout reached"
					}
					_ = e.store.UpdateSessionStatus(context.Background(), sessionID, status, step-1, getBillingUsage(), errMsg)
				}
				return "", err
			}
			targetTokens, matched := ParseContextLengthError(err)
			if !matched || retry == maxTurnRetries {
				e.eventHandler(Event{Type: EventError, Step: step, Duration: callDuration, Error: err})
				if e.store != nil && sessionID != "" {
					_ = e.store.UpdateSessionStatus(ctx, sessionID, persistence.StatusFailed, step-1, getBillingUsage(), err.Error())
				}
				return "", fmt.Errorf("step %d LLM call failed: %w", step, err)
			}

			e.eventHandler(Event{
				Type:     EventContextRetrying,
				Step:     step,
				Duration: callDuration,
				Content:  fmt.Sprintf("Context limit exceeded; ratcheting down and forcing compaction (retry %d/%d)", retry+1, maxTurnRetries),
				Error:    err,
			})
			e.emitNotification(ctx, sessionID, fmt.Sprintf("Context limit exceeded; compacting and retrying (%d/%d)", retry+1, maxTurnRetries))

			if err := session.DownscaleWatermark(targetTokens); err != nil {
				if errors.Is(err, history.ErrContextExhausted) {
					e.eventHandler(Event{Type: EventContextExhausted, Step: step, Error: err})
					if e.store != nil && sessionID != "" {
						_ = e.store.UpdateSessionStatus(ctx, sessionID, persistence.StatusFailed, step-1, getBillingUsage(), err.Error())
					}
					return "", err
				}
				e.eventHandler(Event{Type: EventError, Step: step, Error: err})
				if e.store != nil && sessionID != "" {
					_ = e.store.UpdateSessionStatus(ctx, sessionID, persistence.StatusFailed, step-1, getBillingUsage(), err.Error())
				}
				return "", fmt.Errorf("downscale watermark failed: %w", err)
			}

			e.eventHandler(Event{Type: EventCompactionStart, Step: step})
			if err := session.ForceCompaction(ctx, activeCompClient, activeModel); err != nil {
				if errors.Is(err, history.ErrContextExhausted) {
					e.eventHandler(Event{Type: EventContextExhausted, Step: step, Error: err})
					if e.store != nil && sessionID != "" {
						_ = e.store.UpdateSessionStatus(ctx, sessionID, persistence.StatusFailed, step-1, getBillingUsage(), err.Error())
					}
					return "", err
				}
				if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
					return "", err
				}
				e.eventHandler(Event{Type: EventError, Step: step, Error: err})
				if e.store != nil && sessionID != "" {
					_ = e.store.UpdateSessionStatus(ctx, sessionID, persistence.StatusFailed, step-1, getBillingUsage(), err.Error())
				}
				return "", fmt.Errorf("force compaction failed: %w", err)
			}
			e.eventHandler(Event{Type: EventCompactionDone, Step: step})
		}

		if completionErr != nil {
			return "", completionErr
		}

		// Emit reasoning event if model produced chain-of-thought tokens
		if genResp.ReasoningContent != "" {
			e.eventHandler(Event{
				Type:      EventReasoning,
				Step:      step,
				Timestamp: time.Now(),
				Content:   genResp.ReasoningContent,
				Protocol:  genResp.Protocol,
				Usage:     genResp.Usage,
			})
		}

		// Record provider thinking blocks and thought signatures for faithful multi-turn replay.
		e.recordThinkingMetadata(genResp)

		// If no tools called, task has concluded
		if len(genResp.ToolCalls) == 0 {
			session.CommitSimpleAssistant(genResp.ToChatMessage())
			var turnRec *persistence.TurnRecord
			if e.store != nil && sessionID != "" {
				turnRec = &persistence.TurnRecord{
					SessionID:          sessionID,
					ConversationTurnID: conversationTurnID,
					StepNumber:         step,
					Role:               "assistant",
					Content:            genResp.Content,
					ReasoningContent:   genResp.ReasoningContent,
					TokenUsage: persistence.TokenUsage{
						PromptTokens:     genResp.Usage.PromptTokens,
						CompletionTokens: genResp.Usage.CompletionTokens,
						ReasoningTokens:  genResp.Usage.ReasoningTokens,
						CacheReadTokens:  genResp.Usage.CacheReadTokens,
						CacheWriteTokens: genResp.Usage.CacheWriteTokens,
						TotalTokens:      genResp.Usage.TotalTokens,
					},
					DurationMs: time.Since(stepStartTime).Milliseconds(),
					CreatedAt:  time.Now().UTC(),
				}
			}
			textComplete := Event{
				Type:      EventTextComplete,
				Step:      step,
				Timestamp: time.Now(),
				Content:   genResp.Content,
				Protocol:  genResp.Protocol,
				Usage:     genResp.Usage,
			}
			finished := Event{
				Type:      EventFinished,
				Step:      step,
				Timestamp: time.Now(),
				Content:   genResp.Content,
				Protocol:  genResp.Protocol,
				Usage:     genResp.Usage,
			}
			var commit func() error
			if turnRec != nil {
				commit = func() error { return e.store.CommitTurn(ctx, turnRec, step, getBillingUsage()) }
			}
			if err := e.commitAndEmit(commit, textComplete, finished); err != nil {
				e.eventHandler(Event{Type: EventError, Step: step, Error: err})
				return "", fmt.Errorf("persist completed conversation step: %w", err)
			}
			if e.store != nil && sessionID != "" {
				_ = e.store.UpdateSessionStatus(ctx, sessionID, persistence.StatusCompleted, step, getBillingUsage(), "")
			}
			if e.hookRunner != nil && e.depth == 0 {
				_ = e.hookRunner.Run(ctx, hooks.EventStop, hooks.Payload{
					Event:     hooks.EventStop,
					SessionID: sessionID,
					Cwd:       e.workspaceDir,
					Prompt:    lastUserPrompt(session),
					Extra:     map[string]any{"step": step, "status": string(persistence.StatusCompleted)},
				})
			}
			e.lastExecutionResult = &ExecutionResult{
				SessionID:     sessionID,
				Status:        persistence.StatusCompleted,
				Summary:       genResp.Content,
				ModifiedFiles: session.Tracker().ExportData().ModifiedFiles,
				TokenUsage:    getBillingUsage(),
			}
			return genResp.Content, nil
		}

		// Emit conversational text complete before tool calls if content is present
		if genResp.Content != "" {
			e.eventHandler(Event{
				Type:      EventTextComplete,
				Step:      step,
				Timestamp: time.Now(),
				Content:   genResp.Content,
				Protocol:  genResp.Protocol,
				Usage:     genResp.Usage,
			})
		}

		// Dispatch tool calls and accumulate atomically.
		// Consecutive concurrent-safe (read-only / subagent) calls run in parallel
		// with bounded concurrency while preserving deterministic history order and byte caps.
		toolResults := make([]history.ToolResult, 0, len(genResp.ToolCalls))
		cumulativeBytes := 0
		maxTurnBytes := session.MaxTurnOutputBytes()
		var toolAuthorizationErr error

		activityTurnID := conversationTurnID
		if activityTurnID == "" {
			activityTurnID = sessionID
		}

		applyTurnByteCap := func(result string) string {
			cumulativeBytes += len(result)
			if cumulativeBytes > maxTurnBytes {
				exitSuffix := ""
				for _, line := range strings.Split(result, "\n") {
					lower := strings.ToLower(line)
					if strings.Contains(lower, "exit code") || strings.Contains(lower, "exit status") {
						exitSuffix = " | " + strings.TrimSpace(line)
						break
					}
				}
				return "[Output truncated: cumulative turn output limit reached]" + exitSuffix
			}
			return result
		}

		for i := 0; i < len(genResp.ToolCalls); {
			// Partition maximal contiguous run of concurrent-safe tool calls.
			if e.canRunConcurrently(genResp.ToolCalls[i]) {
				j := i + 1
				for j < len(genResp.ToolCalls) && e.canRunConcurrently(genResp.ToolCalls[j]) {
					j++
				}
				if j-i > 1 {
					if err := ctx.Err(); err != nil {
						toolAuthorizationErr = err
						genResp.ToolCalls = genResp.ToolCalls[:i]
						break
					}

					batchLen := j - i
					type parallelToolOutcome struct {
						result    string
						rawResult string
						duration  time.Duration
					}
					outcomes := make([]parallelToolOutcome, batchLen)
					activityIDs := make([]ActivityID, batchLen)

					for offset := 0; offset < batchLen; offset++ {
						tc := &genResp.ToolCalls[i+offset]
						activityID := ActivityID{TurnID: activityTurnID, Step: step, ToolCallID: tc.ID}
						activityIDs[offset] = activityID
						e.eventHandler(Event{
							Type:       EventToolCall,
							Step:       step,
							Timestamp:  time.Now(),
							ToolCallID: tc.ID,
							ToolName:   tc.Name,
							ToolArgs:   tc.Arguments,
							Protocol:   genResp.Protocol,
							ActivityID: activityID,
						})
					}

					maxConc := e.maxConcurrentTools
					if maxConc <= 0 {
						maxConc = defaultMaxConcurrentTools
					}
					sem := make(chan struct{}, maxConc)
					var wg sync.WaitGroup

					for offset := 0; offset < batchLen; offset++ {
						offset := offset
						tc := genResp.ToolCalls[i+offset]
						actID := activityIDs[offset]
						wg.Add(1)
						go func() {
							defer wg.Done()
							sem <- struct{}{}
							defer func() { <-sem }()

							startTool := time.Now()
							var res string
							var rawRes string
							func() {
								defer func() {
									if r := recover(); r != nil {
										res = fmt.Sprintf("Tool panic: %v", r)
									}
								}()
								toolCtx := ctx
								if tc.Name == "invoke_subagent" {
									toolCtx = withParentActivity(ctx, actID)
								}
								rawArgs := json.RawMessage(tc.Arguments)
								if e.hookRunner != nil {
									preRes := e.hookRunner.Run(toolCtx, hooks.EventPreToolUse, hooks.Payload{
										Event:     hooks.EventPreToolUse,
										SessionID: sessionID,
										Cwd:       e.workspaceDir,
										ToolName:  tc.Name,
										ToolInput: rawArgs,
									})
									if preRes.Blocked {
										res = fmt.Sprintf("Tool %s blocked by PreToolUse hook: %s\nexit code: 2", tc.Name, preRes.Feedback)
										return
									}
								}
								res = e.registry.Dispatch(toolCtx, tc.Name, rawArgs)
								rawRes = res
								if e.hookRunner != nil {
									postPayload := hooks.Payload{
										Event:      hooks.EventPostToolUse,
										SessionID:  sessionID,
										Cwd:        e.workspaceDir,
										ToolName:   tc.Name,
										ToolInput:  rawArgs,
										ToolOutput: res,
									}
									if parseToolExitCode(res) != 0 {
										postPayload.ToolError = res
										_ = e.hookRunner.Run(toolCtx, hooks.EventPostToolUseFailure, hooks.Payload{
											Event:      hooks.EventPostToolUseFailure,
											SessionID:  sessionID,
											Cwd:        e.workspaceDir,
											ToolName:   tc.Name,
											ToolInput:  rawArgs,
											ToolOutput: res,
											ToolError:  res,
										})
									}
									if postRes := e.hookRunner.Run(toolCtx, hooks.EventPostToolUse, postPayload); postRes.Blocked && postRes.Feedback != "" {
										res = fmt.Sprintf("%s\n[PostToolUse hook feedback]: %s", res, postRes.Feedback)
									}
								}
							}()
							outcomes[offset] = parallelToolOutcome{
								result:    res,
								rawResult: rawRes,
								duration:  time.Since(startTool),
							}
						}()
					}
					wg.Wait()

					for offset := 0; offset < batchLen; offset++ {
						tc := &genResp.ToolCalls[i+offset]
						outcome := outcomes[offset]
						exitCode := parseToolExitCode(outcome.result)
						if exitCode == 0 {
							imgSource := outcome.rawResult
							if imgSource == "" {
								imgSource = outcome.result
							}
							e.maybeAttachReadImage(tc.Name, json.RawMessage(tc.Arguments), imgSource)
						}
						if exitCode != 0 {
							session.RecordError(fmt.Sprintf("%s: %s", tc.Name, outcome.result))
						}
						capped := applyTurnByteCap(outcome.result)
						e.eventHandler(Event{
							Type:         EventToolResult,
							Step:         step,
							Timestamp:    time.Now(),
							Duration:     outcome.duration,
							ToolCallID:   tc.ID,
							ToolName:     tc.Name,
							ToolResult:   capped,
							ToolExitCode: exitCode,
							Protocol:     genResp.Protocol,
							ActivityID:   activityIDs[offset],
						})
						toolResults = append(toolResults, history.ToolResult{
							ToolCallID: tc.ID,
							Name:       tc.Name,
							Content:    capped,
						})
					}

					i = j
					continue
				}
			}

			// Sequential path for mutating, approval-gated, unknown, or single tool calls.
			tc := &genResp.ToolCalls[i]
			args := json.RawMessage(tc.Arguments)
			var denied *ToolDeniedError
			blockedByPlanMode := false
			var tool tools.Tool
			toolExists := false
			if e.registry != nil {
				tool, toolExists = e.registry.Get(tc.Name)
			}
			if e.PlanMode() && toolExists && !isPlanModeAllowedTool(tool) {
				blockedByPlanMode = true
			} else if e.toolInterceptor != nil && toolExists {
				if e.hookRunner != nil {
					permRes := e.hookRunner.Run(ctx, hooks.EventPermissionRequest, hooks.Payload{
						Event:     hooks.EventPermissionRequest,
						SessionID: sessionID,
						Cwd:       e.workspaceDir,
						ToolName:  tc.Name,
						ToolInput: args,
					})
					if permRes.Blocked {
						reason := strings.TrimSpace(permRes.Feedback)
						if reason == "" {
							reason = "blocked by PermissionRequest hook"
						}
						denied = &ToolDeniedError{Reason: reason}
					}
				}
				if denied == nil {
					allow, modifiedArgs, err := e.toolInterceptor(ctx, tc.Name, args)
					if err != nil && !errors.As(err, &denied) {
						toolAuthorizationErr = fmt.Errorf("authorize tool %s: %w", tc.Name, err)
						genResp.ToolCalls = genResp.ToolCalls[:i]
						break
					}
					if denied == nil && !allow {
						denied = &ToolDeniedError{Reason: "denied by user"}
					}
					if denied == nil && len(modifiedArgs) > 0 {
						if !json.Valid(modifiedArgs) {
							toolAuthorizationErr = fmt.Errorf("authorize tool %s: modified arguments are not valid JSON", tc.Name)
							genResp.ToolCalls = genResp.ToolCalls[:i]
							break
						}
						args = modifiedArgs
						tc.Arguments = string(modifiedArgs)
					}
				}
			}
			// An approval may race cancellation, including a child deadline.
			if err := ctx.Err(); err != nil {
				toolAuthorizationErr = err
				genResp.ToolCalls = genResp.ToolCalls[:i]
				break
			}
			activityID := ActivityID{TurnID: activityTurnID, Step: step, ToolCallID: tc.ID}
			e.eventHandler(Event{
				Type:       EventToolCall,
				Step:       step,
				Timestamp:  time.Now(),
				ToolCallID: tc.ID,
				ToolName:   tc.Name,
				ToolArgs:   string(args),
				Protocol:   genResp.Protocol,
				ActivityID: activityID,
			})

			startTool := time.Now()
			result := ""
			blockedByHook := false
			if blockedByPlanMode {
				result = fmt.Sprintf("Plan mode active: tool %s is blocked because only read-only tools are permitted in plan mode. Continue analyzing and planning without modifying files or executing mutating commands.\nexit code: 1", tc.Name)
			} else if denied != nil {
				reason := strings.TrimSpace(denied.Reason)
				if reason == "" {
					reason = "denied by user"
				}
				result = fmt.Sprintf("Tool %s execution denied by user: %s\nexit code: 1", tc.Name, reason)
			} else if e.registry == nil {
				result = "Tool error: tool registry is not configured"
			} else {
				toolCtx := ctx
				if tc.Name == "invoke_subagent" {
					toolCtx = withParentActivity(ctx, activityID)
				}
				if e.hookRunner != nil {
					preRes := e.hookRunner.Run(toolCtx, hooks.EventPreToolUse, hooks.Payload{
						Event:     hooks.EventPreToolUse,
						SessionID: sessionID,
						Cwd:       e.workspaceDir,
						ToolName:  tc.Name,
						ToolInput: args,
					})
					if preRes.Blocked {
						blockedByHook = true
						result = fmt.Sprintf("Tool %s blocked by PreToolUse hook: %s\nexit code: 2", tc.Name, preRes.Feedback)
					}
				}
				if !blockedByHook {
					result = e.registry.Dispatch(toolCtx, tc.Name, args)
					if parseToolExitCode(result) == 0 {
						e.maybeAttachReadImage(tc.Name, args, result)
					}
					if e.hookRunner != nil {
						postPayload := hooks.Payload{
							Event:      hooks.EventPostToolUse,
							SessionID:  sessionID,
							Cwd:        e.workspaceDir,
							ToolName:   tc.Name,
							ToolInput:  args,
							ToolOutput: result,
						}
						if parseToolExitCode(result) != 0 {
							postPayload.ToolError = result
							_ = e.hookRunner.Run(toolCtx, hooks.EventPostToolUseFailure, hooks.Payload{
								Event:      hooks.EventPostToolUseFailure,
								SessionID:  sessionID,
								Cwd:        e.workspaceDir,
								ToolName:   tc.Name,
								ToolInput:  args,
								ToolOutput: result,
								ToolError:  result,
							})
						}
						if postRes := e.hookRunner.Run(toolCtx, hooks.EventPostToolUse, postPayload); postRes.Blocked && postRes.Feedback != "" {
							result = fmt.Sprintf("%s\n[PostToolUse hook feedback]: %s", result, postRes.Feedback)
						}
					}
				}
			}
			toolDuration := time.Since(startTool)
			exitCode := parseToolExitCode(result)
			if !blockedByPlanMode && denied == nil && !blockedByHook && exitCode == 0 {
				for _, path := range extractModifiedToolPaths(e.workspaceDir, tc.Name, args) {
					session.RecordFileAccess(path, "modified")
				}
			}
			if !blockedByPlanMode && denied == nil && !blockedByHook && exitCode == 0 {
				result = e.maybeAppendPostEditDiagnostics(ctx, tc.Name, args, exitCode, result)
			}

			// Telemetry hook: track execution errors for StateTracker
			if exitCode != 0 {
				session.RecordError(fmt.Sprintf("%s: %s", tc.Name, result))
			}

			// Invariant refresh: reload system anchor if durable notes or skills were updated
			if !blockedByPlanMode && denied == nil && !blockedByHook && exitCode == 0 && e.memoryMgr != nil &&
				(tc.Name == "save_memory" || tc.Name == "create_skill" || tc.Name == "manage_skill") {
				if refreshedPrompt, err := e.memoryMgr.LoadSystemPrompt(); err == nil {
					session.ReloadSystemAnchor(refreshedPrompt)
				}
			}

			// Headroom protection: cap cumulative tool outputs within turn
			result = applyTurnByteCap(result)

			e.eventHandler(Event{
				Type:         EventToolResult,
				Step:         step,
				Timestamp:    time.Now(),
				Duration:     toolDuration,
				ToolCallID:   tc.ID,
				ToolName:     tc.Name,
				ToolResult:   result,
				ToolExitCode: exitCode,
				Protocol:     genResp.Protocol,
				ActivityID:   activityID,
			})

			toolResults = append(toolResults, history.ToolResult{
				ToolCallID: tc.ID,
				Name:       tc.Name,
				Content:    result,
			})
			i++
		}
		if toolAuthorizationErr != nil && len(toolResults) == 0 {
			return "", toolAuthorizationErr
		}

		// Atomic turn block commit
		session.CommitToolTurn(genResp.ToChatMessage(), toolResults)

		if e.store != nil && sessionID != "" {
			toolCalls := make([]persistence.ToolCallRecord, len(toolResults))
			for i, tr := range toolResults {
				argsStr := ""
				for _, tc := range genResp.ToolCalls {
					if tc.ID == tr.ToolCallID {
						argsStr = tc.Arguments
						break
					}
				}
				toolCalls[i] = persistence.ToolCallRecord{
					ID:       tr.ToolCallID,
					Name:     tr.Name,
					Args:     argsStr,
					Result:   tr.Content,
					ExitCode: parseToolExitCode(tr.Content),
				}
			}
			turnRec := &persistence.TurnRecord{
				SessionID:          sessionID,
				ConversationTurnID: conversationTurnID,
				StepNumber:         step,
				Role:               "assistant",
				Content:            genResp.Content,
				ReasoningContent:   genResp.ReasoningContent,
				ToolCalls:          toolCalls,
				TokenUsage: persistence.TokenUsage{
					PromptTokens:     genResp.Usage.PromptTokens,
					CompletionTokens: genResp.Usage.CompletionTokens,
					ReasoningTokens:  genResp.Usage.ReasoningTokens,
					CacheReadTokens:  genResp.Usage.CacheReadTokens,
					CacheWriteTokens: genResp.Usage.CacheWriteTokens,
					TotalTokens:      genResp.Usage.TotalTokens,
				},
				DurationMs: time.Since(stepStartTime).Milliseconds(),
				CreatedAt:  time.Now().UTC(),
			}
			persistCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
			commitErr := e.commitAndEmit(func() error { return e.store.CommitTurn(persistCtx, turnRec, step, getBillingUsage()) }, Event{
				Type: EventStepCommitted, Step: step, Timestamp: time.Now(), Content: genResp.Content, Protocol: genResp.Protocol,
			})
			cancel()
			if commitErr != nil {
				return "", fmt.Errorf("persist conversation tool step: %w", commitErr)
			}
		}

		if ctx.Err() != nil {
			if e.store != nil && sessionID != "" {
				shutdownCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
				_ = e.store.UpdateSessionStatus(shutdownCtx, sessionID, persistence.StatusInterrupted, step, getBillingUsage(), "Process interrupted by signal or user")
				cancel()
			}
			return "", ctx.Err()
		}
		if toolAuthorizationErr != nil {
			return "", toolAuthorizationErr
		}

		if guard.observe(genResp.ToolCalls, toolResults) {
			err := errors.New("stopped because the same tool calls returned identical results repeatedly without progress")
			e.eventHandler(Event{Type: EventError, Step: step, Error: err})
			if e.store != nil && sessionID != "" {
				_ = e.store.UpdateSessionStatus(ctx, sessionID, persistence.StatusFailed, step, getBillingUsage(), err.Error())
			}
			return "", err
		}

		// Watermark check: execute staged micro-pruning or macro-distillation
		preTokens := session.CurrentTokens()
		if preTokens >= int(float64(session.MaxContextTokens())*0.70) {
			if e.hookRunner != nil && e.depth == 0 {
				_ = e.hookRunner.Run(ctx, hooks.EventPreCompact, hooks.Payload{
					Event:     hooks.EventPreCompact,
					SessionID: sessionID,
					Cwd:       e.workspaceDir,
					Extra: map[string]any{
						"before_tokens": preTokens,
						"trigger":       "auto",
					},
				})
			}
			e.eventHandler(Event{Type: EventCompactionStart, Step: step, Timestamp: time.Now()})
		}
		_, wmModel, wmCompClient := e.currentProviderAndModel()
		if err := session.EnsureWatermarks(ctx, wmCompClient, wmModel); err != nil {
			if errors.Is(err, history.ErrContextExhausted) {
				e.eventHandler(Event{Type: EventContextExhausted, Step: step, Error: err})
				e.emitNotification(ctx, sessionID, fmt.Sprintf("Context exhausted: %v", err))
				if e.store != nil && sessionID != "" {
					_ = e.store.UpdateSessionStatus(ctx, sessionID, persistence.StatusFailed, step, getBillingUsage(), err.Error())
				}
				return "", err
			}
			if errors.Is(err, context.Canceled) || errors.Is(err, context.DeadlineExceeded) {
				return "", err
			}
			e.eventHandler(Event{Type: EventError, Step: step, Error: err})
			if e.store != nil && sessionID != "" {
				_ = e.store.UpdateSessionStatus(ctx, sessionID, persistence.StatusFailed, step, getBillingUsage(), err.Error())
			}
			return "", fmt.Errorf("context compaction failed: %w", err)
		}
		if session.CurrentTokens() < preTokens {
			e.eventHandler(Event{Type: EventCompactionDone, Step: step, Timestamp: time.Now()})
			e.emitNotification(ctx, sessionID, fmt.Sprintf("Auto-compacted context from %d to %d tokens", preTokens, session.CurrentTokens()))
			if e.store != nil && sessionID != "" && session.EpisodicNarrative() != "" {
				narrative, trackerJSON, currentTokens := session.ExtractSnapshot()
				snapRec := &persistence.SnapshotRecord{
					SessionID:          sessionID,
					StepNumber:         session.LastCompactedStep(),
					DistilledNarrative: narrative,
					StateTrackerJSON:   trackerJSON,
					CurrentTokens:      currentTokens,
					CreatedAt:          time.Now().UTC(),
				}
				if err := e.commitAndEmit(func() error { return e.store.SaveSnapshot(ctx, snapRec) }, Event{
					Type: EventSnapshotCommitted, Step: snapRec.StepNumber, Timestamp: time.Now(),
				}); err != nil {
					return "", fmt.Errorf("persist conversation snapshot: %w", err)
				}
			}
		}
	}

	// Reserve-Step Budget Exhaustion Synthesis:
	// For subagents (depth > 0), if maximum step budget is exhausted without finishing,
	// make a forced non-tool attempt to synthesize findings so the parent receives analytical output.
	synthProv, synthModel, _ := e.currentProviderAndModel()
	if e.depth > 0 && synthProv != nil {
		synthesisPrompt := "You have reached your maximum step budget. Do not call any tools. Provide a concise, complete synthesis of your findings, touched files, and any unresolved blockers based on your execution so far."
		msgs := append(session.CompileMessages(), openai.UserMessage(synthesisPrompt))

		genReq := provider.GenerateRequest{
			Model:           synthModel,
			Messages:        msgs,
			Tools:           nil, // No tools allowed during emergency synthesis
			ReasoningEffort: e.ReasoningEffort(),
			IsLocal:         e.isLocal,
			LocalNumCtx:     session.MaxContextTokens(),
		}
		synthResp, err := e.callProviderNonStreamingWithRetry(ctx, genReq)
		if err == nil && synthResp.Content != "" {
			cumulativeUsage.PromptTokens += synthResp.Usage.PromptTokens
			cumulativeUsage.CompletionTokens += synthResp.Usage.CompletionTokens
			cumulativeUsage.ReasoningTokens += synthResp.Usage.ReasoningTokens
			cumulativeUsage.CacheReadTokens += synthResp.Usage.CacheReadTokens
			cumulativeUsage.CacheWriteTokens += synthResp.Usage.CacheWriteTokens
			cumulativeUsage.TotalTokens += synthResp.Usage.TotalTokens
			e.addSessionUsage(synthResp.Usage)

			synthStep := totalMaxSteps + 1
			if e.store != nil && sessionID != "" {
				turnRec := &persistence.TurnRecord{
					SessionID:          sessionID,
					ConversationTurnID: conversationTurnID,
					StepNumber:         synthStep,
					Role:               "assistant",
					Content:            synthResp.Content,
					TokenUsage: persistence.TokenUsage{
						PromptTokens:     synthResp.Usage.PromptTokens,
						CompletionTokens: synthResp.Usage.CompletionTokens,
						ReasoningTokens:  synthResp.Usage.ReasoningTokens,
						CacheReadTokens:  synthResp.Usage.CacheReadTokens,
						CacheWriteTokens: synthResp.Usage.CacheWriteTokens,
						TotalTokens:      synthResp.Usage.TotalTokens,
					},
					DurationMs: 0,
					CreatedAt:  time.Now().UTC(),
				}
				if err := e.commitAndEmit(func() error { return e.store.CommitTurn(ctx, turnRec, synthStep, getBillingUsage()) }, Event{
					Type: EventStepCommitted, Step: synthStep, Content: synthResp.Content, Timestamp: time.Now(),
				}); err != nil {
					return "", fmt.Errorf("persist synthesized step: %w", err)
				}
				_ = e.store.UpdateSessionStatus(ctx, sessionID, persistence.StatusFailed, synthStep, getBillingUsage(), "maximum step budget reached (synthesized)")
			}
			e.lastExecutionResult = &ExecutionResult{
				SessionID:     sessionID,
				Status:        persistence.StatusFailed,
				Summary:       synthResp.Content,
				ModifiedFiles: session.Tracker().ExportData().ModifiedFiles,
				TokenUsage:    getBillingUsage(),
			}
			return fmt.Sprintf("[Subagent: budget_exhausted] %s", synthResp.Content), nil
		}
	}

	maxStepErr := fmt.Errorf("reached maximum step budget (%d) without finishing", totalMaxSteps)
	if e.store != nil && sessionID != "" {
		_ = e.store.UpdateSessionStatus(ctx, sessionID, persistence.StatusFailed, totalMaxSteps, getBillingUsage(), maxStepErr.Error())
	}
	e.lastExecutionResult = &ExecutionResult{
		SessionID:     sessionID,
		Status:        persistence.StatusFailed,
		Summary:       maxStepErr.Error(),
		ModifiedFiles: session.Tracker().ExportData().ModifiedFiles,
		TokenUsage:    getBillingUsage(),
	}
	e.eventHandler(Event{Type: EventError, Error: maxStepErr})
	return "", maxStepErr
}

func (e *Engine) callProviderWithRetry(ctx context.Context, step int, req provider.GenerateRequest) (*provider.GenerateResponse, error) {
	prov, _, _ := e.currentProviderAndModel()
	callbacks := func(onVisible func()) provider.StreamCallbacks {
		return provider.StreamCallbacks{
			OnTextDelta: func(delta string) error {
				if delta != "" {
					if onVisible != nil {
						onVisible()
					}
					e.eventHandler(Event{Type: EventTextDelta, Step: step, Timestamp: time.Now(), Content: delta, Protocol: prov.Protocol()})
				}
				return ctx.Err()
			},
			OnReasoningDelta: func(delta string) error {
				if delta != "" {
					if onVisible != nil {
						onVisible()
					}
					e.eventHandler(Event{Type: EventReasoningDelta, Step: step, Timestamp: time.Now(), Content: delta, Protocol: prov.Protocol()})
				}
				return ctx.Err()
			},
			OnToolArgDelta: func(toolID, toolName, argDelta string) {
				if argDelta != "" {
					if onVisible != nil {
						onVisible()
					}
					e.eventHandler(Event{
						Type:       EventToolArgDelta,
						Step:       step,
						Timestamp:  time.Now(),
						ToolCallID: toolID,
						ToolName:   toolName,
						ToolArgs:   argDelta,
						Protocol:   prov.Protocol(),
						ActivityID: ActivityID{Step: step, ToolCallID: toolID},
					})
				}
			},
		}
	}

	if _, alreadyWrapped := prov.(*provider.RetryProvider); alreadyWrapped {
		if reasoningProvider, ok := prov.(provider.ReasoningStreamProvider); ok {
			return reasoningProvider.GenerateStreamWithCallbacks(ctx, req, callbacks(nil))
		}
		if streamingProvider, ok := prov.(provider.StreamModelProvider); ok {
			return streamingProvider.GenerateStream(ctx, req, callbacks(nil).OnTextDelta)
		}
		return prov.Generate(ctx, req)
	}

	var resp *provider.GenerateResponse
	visible := false
	markVisible := func() { visible = true }
	err := e.retryPolicy.Do(ctx, func() bool { return !visible }, func() error {
		var r *provider.GenerateResponse
		var callErr error
		if reasoningProvider, ok := prov.(provider.ReasoningStreamProvider); ok {
			r, callErr = reasoningProvider.GenerateStreamWithCallbacks(ctx, req, callbacks(markVisible))
		} else if streamingProvider, ok := prov.(provider.StreamModelProvider); ok {
			r, callErr = streamingProvider.GenerateStream(ctx, req, callbacks(markVisible).OnTextDelta)
		} else {
			r, callErr = prov.Generate(ctx, req)
		}
		if callErr != nil {
			return callErr
		}
		resp = r
		return nil
	})
	if err != nil {
		return nil, err
	}
	return resp, nil
}

func (e *Engine) callProviderNonStreamingWithRetry(ctx context.Context, req provider.GenerateRequest) (*provider.GenerateResponse, error) {
	prov, _, _ := e.currentProviderAndModel()
	if _, alreadyWrapped := prov.(*provider.RetryProvider); alreadyWrapped {
		return prov.Generate(ctx, req)
	}
	var resp *provider.GenerateResponse
	err := e.retryPolicy.Do(ctx, nil, func() error {
		r, callErr := prov.Generate(ctx, req)
		if callErr != nil {
			return callErr
		}
		resp = r
		return nil
	})
	if err != nil {
		return nil, err
	}
	return resp, nil
}

func (e *Engine) recordThinkingMetadata(resp *provider.GenerateResponse) {
	if resp == nil || len(resp.ToolCalls) == 0 {
		return
	}
	hasThinking := len(resp.ThinkingBlocks) > 0
	hasSig := false
	for _, tc := range resp.ToolCalls {
		if tc.ThoughtSignature != "" {
			hasSig = true
			break
		}
	}
	if !hasThinking && !hasSig {
		return
	}
	e.stateMu.Lock()
	defer e.stateMu.Unlock()
	if hasThinking {
		if e.thinkingBlocksByToolCall == nil {
			e.thinkingBlocksByToolCall = make(map[string][]provider.ThinkingBlock)
		}
		cp := make([]provider.ThinkingBlock, len(resp.ThinkingBlocks))
		copy(cp, resp.ThinkingBlocks)
		e.thinkingBlocksByToolCall[resp.ToolCalls[0].ID] = cp
	}
	if hasSig {
		if e.thoughtSigsByToolCall == nil {
			e.thoughtSigsByToolCall = make(map[string]string)
		}
		for _, tc := range resp.ToolCalls {
			if tc.ThoughtSignature != "" {
				e.thoughtSigsByToolCall[tc.ID] = tc.ThoughtSignature
			}
		}
	}
}

func (e *Engine) snapshotThinkingMetadata() (map[string][]provider.ThinkingBlock, map[string]string) {
	e.stateMu.RLock()
	defer e.stateMu.RUnlock()
	var tbs map[string][]provider.ThinkingBlock
	if len(e.thinkingBlocksByToolCall) > 0 {
		tbs = make(map[string][]provider.ThinkingBlock, len(e.thinkingBlocksByToolCall))
		for k, v := range e.thinkingBlocksByToolCall {
			tbs[k] = v
		}
	}
	var sigs map[string]string
	if len(e.thoughtSigsByToolCall) > 0 {
		sigs = make(map[string]string, len(e.thoughtSigsByToolCall))
		for k, v := range e.thoughtSigsByToolCall {
			sigs[k] = v
		}
	}
	return tbs, sigs
}

// canRunConcurrently reports whether a tool call can safely run in parallel with
// adjacent concurrent-safe calls without bypassing interactive approvals or mutating ordering.
func (e *Engine) canRunConcurrently(tc provider.ToolCall) bool {
	if e.registry == nil {
		return false
	}
	tool, ok := e.registry.Get(tc.Name)
	if !ok || !isConcurrentSafeTool(tool) {
		return false
	}
	if e.PlanMode() && !isPlanModeAllowedTool(tool) {
		return false
	}
	// Permission rules (Deny / Ask) must always route through the sequential
	// authorization path so parallel batches can never bypass them.
	switch e.evaluatePermissionRuleMatch(tc.Name, json.RawMessage(tc.Arguments)) {
	case ruleMatchDeny, ruleMatchAsk:
		return false
	}
	if e.toolInterceptor == nil {
		return true
	}
	if e.policy == (policy.Policy{}) {
		// Custom caller-installed interceptor: preserve sequential authorization semantics.
		return false
	}
	if err := e.policy.Validate(); err != nil {
		return false
	}
	if e.policy.FullAccess() {
		return true
	}
	// Under standard policy, built-in read-only tools auto-approve unless Approval == "always".
	if isAutoApprovedReadOnlyTool(tool) {
		return e.policy.Approval != "always"
	}
	return false
}

// toolDeclaresReadOnly checks optional ReadOnly() / IsReadOnly() interfaces.
func toolDeclaresReadOnly(tool tools.Tool) (bool, bool) {
	if tool == nil {
		return false, false
	}
	if ro, ok := tool.(interface{ ReadOnly() bool }); ok {
		return ro.ReadOnly(), true
	}
	if ro, ok := tool.(interface{ IsReadOnly() bool }); ok {
		return ro.IsReadOnly(), true
	}
	return false, false
}

func isPlanModeAllowedTool(tool tools.Tool) bool {
	if tool == nil {
		return false
	}
	if strings.HasPrefix(tool.Name(), "mcp_") {
		return isReadOnlyMCPTool(tool)
	}
	if ro, declared := toolDeclaresReadOnly(tool); declared {
		return ro
	}
	if isAutoApprovedReadOnlyTool(tool) {
		return true
	}
	switch tool.Name() {
	case "read_file", "list_directory", "search_files", "glob", "load_skill", "recall_sessions":
		return true
	}
	return false
}

func isConcurrentSafeTool(tool tools.Tool) bool {
	if tool == nil {
		return false
	}
	if strings.HasPrefix(tool.Name(), "mcp_") {
		return isReadOnlyMCPTool(tool)
	}
	if ro, declared := toolDeclaresReadOnly(tool); declared {
		return ro
	}
	switch tool.(type) {
	case *tools.ReadFileTool, *tools.ListDirectoryTool, *tools.SearchFilesTool, *tools.GlobTool, *InvokeSubagentTool:
		return true
	}
	switch tool.Name() {
	case "read_file", "list_directory", "search_files", "glob", "load_skill", "recall_sessions", "invoke_subagent":
		return true
	}
	return isReadOnlyMCPTool(tool)
}

func lastUserPrompt(session *history.Session) string {
	if session == nil {
		return ""
	}
	msgs := session.CompileMessages()
	for i := len(msgs) - 1; i >= 0; i-- {
		if msgs[i].OfUser != nil {
			if msgs[i].OfUser.Content.OfString.Valid() {
				return msgs[i].OfUser.Content.OfString.Value
			}
		}
	}
	return ""
}

func (e *Engine) emitNotification(ctx context.Context, sessionID, message string) {
	if e.hookRunner == nil || e.depth != 0 {
		return
	}
	_ = e.hookRunner.Run(ctx, hooks.EventNotification, hooks.Payload{
		Event:     hooks.EventNotification,
		SessionID: sessionID,
		Cwd:       e.workspaceDir,
		Prompt:    message,
		Extra:     map[string]any{"message": message},
	})
}

func generateSessionID() string {
	b := make([]byte, 6)
	_, _ = rand.Read(b)
	return fmt.Sprintf("sess_%s_%x", time.Now().UTC().Format("20060102150405"), b)
}

func mapTurnRecordToBlock(tr *persistence.TurnRecord) history.TurnBlock {
	if tr.Role == "user" {
		b := history.NewUserBlock(tr.Content)
		b.StepNumber = tr.StepNumber
		return b
	}
	if len(tr.ToolCalls) == 0 {
		msg := openai.ChatCompletionMessage{Role: "assistant", Content: tr.Content}
		b := history.NewAssistantSimpleBlock(msg)
		b.StepNumber = tr.StepNumber
		return b
	}

	toolCalls := make([]openai.ChatCompletionMessageToolCall, len(tr.ToolCalls))
	results := make([]history.ToolResult, len(tr.ToolCalls))
	for i, tc := range tr.ToolCalls {
		toolCalls[i] = openai.ChatCompletionMessageToolCall{
			ID:   tc.ID,
			Type: "function",
			Function: openai.ChatCompletionMessageToolCallFunction{
				Name:      tc.Name,
				Arguments: tc.Args,
			},
		}
		results[i] = history.ToolResult{
			ToolCallID: tc.ID,
			Name:       tc.Name,
			Content:    tc.Result,
		}
	}
	msg := openai.ChatCompletionMessage{
		Role:      "assistant",
		Content:   tr.Content,
		ToolCalls: toolCalls,
	}
	b := history.NewAssistantToolCallBlock(msg, results)
	b.StepNumber = tr.StepNumber
	return b
}

// parseToolExitCode extracts a process exit code from tool output or defaults to 0 on success.
func parseToolExitCode(output string) int {
	// 1. Check for subprocess runner header "Exit Code: <N>"
	for _, marker := range []string{"Exit Code: ", "exit code: "} {
		if idx := strings.Index(output, marker); idx != -1 {
			var code int
			if _, err := fmt.Sscanf(output[idx+len(marker):], "%d", &code); err == nil {
				return code
			}
		}
	}

	// 2. Check for standard Go exec error "exit status <N>"
	if idx := strings.Index(output, "exit status "); idx != -1 {
		var code int
		if _, err := fmt.Sscanf(output[idx+len("exit status "):], "%d", &code); err == nil {
			return code
		}
		return 1
	}

	// 3. Tool execution error
	if strings.HasPrefix(output, "Tool error:") || strings.HasPrefix(output, "Error:") || strings.HasPrefix(output, "error:") {
		return -1
	}

	return 0
}

func (e *Engine) maybeAttachReadImage(toolName string, args json.RawMessage, result string) {
	if toolName != "read_file" || e.workspaceDir == "" {
		return
	}
	var imgRes struct {
		Type string `json:"type"`
		Path string `json:"path"`
	}
	if err := json.Unmarshal([]byte(strings.TrimSpace(result)), &imgRes); err != nil || imgRes.Type != "image" {
		return
	}
	relPath := strings.TrimSpace(imgRes.Path)
	if relPath == "" {
		var fileArgs struct {
			Path string `json:"path"`
		}
		if json.Unmarshal(args, &fileArgs) == nil {
			relPath = strings.TrimSpace(fileArgs.Path)
		}
	}
	if relPath == "" {
		return
	}
	normalized := normalizeWorkspacePath(e.workspaceDir, relPath)
	if normalized == "" {
		return
	}
	img, err := provider.LoadImageAttachment(e.workspaceDir, filepath.FromSlash(normalized))
	if err != nil {
		return
	}
	e.AttachImages([]provider.ImagePart{img})
}

func (e *Engine) maybeAppendPostEditDiagnostics(ctx context.Context, toolName string, args json.RawMessage, exitCode int, result string) string {
	if e.postEditDiagnostics == nil || exitCode != 0 {
		return result
	}
	paths := extractModifiedToolPaths(e.workspaceDir, toolName, args)
	if len(paths) == 0 {
		return result
	}
	diagCtx, cancel := context.WithTimeout(ctx, postEditDiagnosticsTimeout)
	defer cancel()
	ch := make(chan string, 1)
	go func() {
		ch <- e.postEditDiagnostics(diagCtx, paths)
	}()
	select {
	case diag := <-ch:
		if trimmed := strings.TrimSpace(diag); trimmed != "" {
			return result + "\n\n[LSP Diagnostics]\n" + trimmed
		}
	case <-diagCtx.Done():
	}
	return result
}

func extractModifiedToolPaths(workspaceDir, toolName string, args json.RawMessage) []string {
	normalize := func(p string) string {
		if workspaceDir != "" {
			return normalizeWorkspacePath(workspaceDir, p)
		}
		p = filepath.Clean(p)
		if p == "." || p == ".." || strings.HasPrefix(p, ".."+string(filepath.Separator)) {
			return ""
		}
		return filepath.ToSlash(p)
	}

	switch toolName {
	case "edit_file", "write_file", "notebook_edit":
		var fileArgs struct {
			Path string `json:"path"`
		}
		if json.Unmarshal(args, &fileArgs) != nil || fileArgs.Path == "" {
			return nil
		}
		if p := normalize(fileArgs.Path); p != "" {
			return []string{p}
		}
		return nil
	case "apply_patch":
		var patchArgs struct {
			Files []struct {
				Path string `json:"path"`
			} `json:"files"`
		}
		if json.Unmarshal(args, &patchArgs) != nil || len(patchArgs.Files) == 0 {
			return nil
		}
		seen := make(map[string]struct{}, len(patchArgs.Files))
		paths := make([]string, 0, len(patchArgs.Files))
		for _, f := range patchArgs.Files {
			if f.Path == "" {
				continue
			}
			p := normalize(f.Path)
			if p == "" {
				continue
			}
			if _, ok := seen[p]; ok {
				continue
			}
			seen[p] = struct{}{}
			paths = append(paths, p)
		}
		if len(paths) == 0 {
			return nil
		}
		return paths
	default:
		return nil
	}
}

func normalizeWorkspacePath(workspace, path string) string {
	if filepath.IsAbs(path) {
		rel, err := filepath.Rel(workspace, path)
		if err != nil || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) {
			return ""
		}
		path = rel
	}
	path = filepath.Clean(path)
	if path == "." || path == ".." || strings.HasPrefix(path, ".."+string(filepath.Separator)) {
		return ""
	}
	return filepath.ToSlash(path)
}
