package daemon

import (
	"context"
	"crypto/rand"
	"encoding/base64"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/hoangndst/buddy-agent/internal/agent"
	"github.com/hoangndst/buddy-agent/internal/agent/provider"
	"github.com/hoangndst/buddy-agent/internal/checkpoint"
	"github.com/hoangndst/buddy-agent/internal/cost"
	"github.com/hoangndst/buddy-agent/internal/daemon/protocol"
	"github.com/hoangndst/buddy-agent/internal/history"
	"github.com/hoangndst/buddy-agent/internal/persistence"
	"github.com/hoangndst/buddy-agent/internal/policy"
	"github.com/hoangndst/buddy-agent/internal/tools"
)

var errInvalidConversationPageToken = errors.New("invalid conversation.sync page token")

type conversationPageToken struct {
	ConversationID string                         `json:"conversation_id"`
	Revision       int64                          `json:"revision"`
	After          persistence.TranscriptOrderKey `json:"after"`
}

func decodeConversationPageToken(token, conversationID string, requestedRevision int64) (*conversationPageToken, error) {
	raw, err := base64.RawURLEncoding.DecodeString(token)
	if err != nil {
		return nil, errInvalidConversationPageToken
	}
	var decoded conversationPageToken
	if err := json.Unmarshal(raw, &decoded); err != nil || decoded.ConversationID != conversationID || decoded.Revision <= 0 ||
		(requestedRevision > 0 && decoded.Revision != requestedRevision) || decoded.After.HistoryRevision <= 0 ||
		decoded.After.HistoryRevision > decoded.Revision || decoded.After.StableID == "" ||
		(decoded.After.EntryKind != 0 && decoded.After.EntryKind != 1) ||
		(decoded.After.EntryKind == 0 && (decoded.After.StepNumber != 0 || decoded.After.SubmissionSequence <= 0)) ||
		(decoded.After.EntryKind == 1 && (decoded.After.SubmissionSequence != 0 || decoded.After.StepNumber < 0)) {
		return nil, errInvalidConversationPageToken
	}
	return &decoded, nil
}

func encodeConversationPageToken(conversationID string, revision int64, after persistence.TranscriptOrderKey) string {
	encoded, _ := json.Marshal(conversationPageToken{ConversationID: conversationID, Revision: revision, After: after})
	return base64.RawURLEncoding.EncodeToString(encoded)
}

func compareTranscriptOrder(a, b persistence.TranscriptOrderKey) int {
	if a.HistoryRevision != b.HistoryRevision {
		if a.HistoryRevision < b.HistoryRevision {
			return -1
		}
		return 1
	}
	if a.SubmissionSequence != b.SubmissionSequence {
		if a.SubmissionSequence < b.SubmissionSequence {
			return -1
		}
		return 1
	}
	if a.StepNumber != b.StepNumber {
		if a.StepNumber < b.StepNumber {
			return -1
		}
		return 1
	}
	if a.EntryKind != b.EntryKind {
		if a.EntryKind < b.EntryKind {
			return -1
		}
		return 1
	}
	return strings.Compare(a.StableID, b.StableID)
}

func selectTranscriptPage(keys []persistence.TranscriptPageKey, pageSize int) ([]persistence.TranscriptPageKey, bool) {
	const (
		fixedFrameReserve = 64 * 1024
		activityReserve   = 256 * 1024
		entryReserve      = 1024
	)
	budget := int64(protocol.DefaultMaxMessageSize - fixedFrameReserve)
	selected := make([]persistence.TranscriptPageKey, 0, min(pageSize, len(keys)))
	var used int64
	for i, key := range keys {
		if len(selected) == pageSize {
			return selected, true
		}
		estimate := key.ContentBytes*6 + entryReserve
		if key.HasActivities {
			estimate += activityReserve
		}
		if len(selected) > 0 && (estimate > budget || used > budget-estimate) {
			return selected, true
		}
		selected = append(selected, key)
		used += estimate
		if len(selected) == 1 && estimate > budget {
			return selected, i+1 < len(keys)
		}
	}
	return selected, false
}

// ConversationWorker keeps a conversation runtime resident and runs its accepted
// prompts in FIFO order. The worker owns the engine cleanup closure.
type ConversationWorker struct {
	mu                  sync.Mutex
	eventMu             sync.Mutex
	broadcastMu         sync.Mutex
	conversationID      string
	engine              *agent.Engine
	runtime             *agent.ConversationRuntime
	store               persistence.Store
	ctx                 context.Context
	cancel              context.CancelFunc
	queue               []*persistence.SubmissionRecord
	pendingSteers       []*persistence.SubmissionRecord
	pending             map[string]struct{}
	attachedSteers      map[string][]string
	queueWake           chan struct{}
	done                chan struct{}
	runStarted          bool
	idleNotifyPending   bool
	active              bool
	currentTurn         string
	currentTurnCtx      context.Context
	currentCancel       context.CancelFunc
	pendingApproval     *pendingConversationApproval
	pendingAskUser      *pendingAskUserRequest
	approvalTimeout     time.Duration
	detachedTimeout     time.Duration
	askUserDetachWait   time.Duration
	sessionToolAllow    map[string]struct{}
	sessionBashAllow    map[string]struct{}
	currentTerminalSent bool
	controller          ClientConn
	subscribers         map[ClientConn]struct{}
	replaying           map[ClientConn][]sequencedEvent
	ring                *EventRingBuffer
	pendingBroadcasts   map[uint64]sequencedEvent
	nextBroadcast       uint64
	workerEpoch         string
	lastDurableSequence uint64
	cleanup             func()
	onIdle              func()
	closed              bool
	evictionStarted     bool
	executionBlocked    string
	cleanupOnce         sync.Once
	workspaceDir        string
	outputStore         *outputStore
	checkpointMgr       *checkpoint.Manager
	todoStore           *tools.TodoStore
	cacheKeepaliveStop  func()
	cacheKeepalivePing  func(context.Context) error
	cacheKeepaliveEvery time.Duration
	doneOnce            sync.Once
}

type pendingConversationApproval struct {
	request      protocol.PermissionRequestNotification
	result       chan protocol.PermissionRespondParams
	disconnected chan struct{}
	detachedAt   time.Time
	deadline     time.Time
	responded    bool
}

type pendingAskUserRequest struct {
	request   protocol.AskUserRequestNotification
	result    chan protocol.AskUserRespondParams
	attached  chan struct{}
	responded bool
}

func earlierTime(a, b time.Time) time.Time {
	if a.IsZero() || b.Before(a) {
		return b
	}
	return a
}

type sequencedEvent struct {
	sequence    uint64
	message     *protocol.JSONRPCMessage
	subscribers []ClientConn
}

// NewConversationWorker creates a resident worker for one persisted conversation.
func NewConversationWorker(parent context.Context, id string, engine *agent.Engine, runtime *agent.ConversationRuntime, controller ClientConn, cleanup func()) (*ConversationWorker, error) {
	if id == "" || engine == nil || runtime == nil || engine.PersistenceStore() == nil {
		return nil, errors.New("conversation worker requires an ID, engine, runtime, and persistence store")
	}
	ctx, cancel := context.WithCancel(parent)
	w := &ConversationWorker{
		conversationID: id, engine: engine, runtime: runtime, store: engine.PersistenceStore(),
		ctx: ctx, cancel: cancel, pending: make(map[string]struct{}), attachedSteers: make(map[string][]string), queueWake: make(chan struct{}, 1),
		done: make(chan struct{}), controller: controller, subscribers: make(map[ClientConn]struct{}), replaying: make(map[ClientConn][]sequencedEvent),
		ring: NewEventRingBuffer(DefaultRingBufferCapacity), pendingBroadcasts: make(map[uint64]sequencedEvent), nextBroadcast: 1, workerEpoch: generateWorkerID("epoch"), cleanup: cleanup,
		approvalTimeout: 15 * time.Minute, detachedTimeout: 5 * time.Minute, askUserDetachWait: 30 * time.Second,
		sessionToolAllow: make(map[string]struct{}), sessionBashAllow: make(map[string]struct{}),
		workspaceDir: engine.WorkspaceDir(), outputStore: newOutputStore(), todoStore: tools.NewTodoStore(),
	}
	if controller != nil {
		w.subscribers[controller] = struct{}{}
	}
	w.attachTodoTool(engine)
	w.attachAskUserTool(engine)
	w.startCacheKeepalive(engine)
	engine.SetConversationCommitHook(w.commitWithEvents)
	engine.SetConversationBoundaryHook(w.beforeModelRequest)
	engine.SetToolInterceptor(w.interceptTool)
	runtime.SetApplySubmissionHook(w.applySubmission)
	runtime.SetTurnOutcomeHook(w.finishTurn)
	return w, nil
}

func (w *ConversationWorker) startCacheKeepalive(engine *agent.Engine) {
	w.stopCacheKeepalive()
	if engine == nil {
		return
	}
	if !strings.EqualFold(strings.TrimSpace(os.Getenv("BUDDY_CACHE_KEEPALIVE")), "true") {
		return
	}
	if !strings.EqualFold(strings.TrimSpace(engine.ProviderAPIType()), "anthropic") {
		return
	}
	interval := w.cacheKeepaliveEvery
	if interval <= 0 {
		interval = provider.DefaultCacheKeepaliveInterval
	}
	pingFn := w.cacheKeepalivePing
	if pingFn == nil {
		pingFn = func(context.Context) error { return nil }
	}
	stop := provider.StartCacheKeepalive(w.ctx, interval, pingFn)
	w.mu.Lock()
	w.cacheKeepaliveStop = stop
	w.mu.Unlock()
}

func (w *ConversationWorker) stopCacheKeepalive() {
	w.mu.Lock()
	stop := w.cacheKeepaliveStop
	w.cacheKeepaliveStop = nil
	w.mu.Unlock()
	if stop != nil {
		stop()
	}
}

func (w *ConversationWorker) attachTodoTool(engine *agent.Engine) {
	if engine == nil || engine.Registry() == nil {
		return
	}
	var store *tools.TodoStore
	if existing, ok := engine.Registry().Get("todo_write"); ok {
		if tw, ok := existing.(*tools.TodoWriteTool); ok && tw.Store() != nil {
			store = tw.Store()
		}
	}
	if store == nil {
		store = w.todoStore
		if store == nil {
			store = tools.NewTodoStore()
		}
		engine.Registry().Register(tools.NewTodoWriteTool(store))
	}
	w.todoStore = store
	store.OnChange(func(items []tools.TodoItem) {
		encoded, err := json.Marshal(items)
		if err != nil {
			return
		}
		w.EmitEvent(agent.Event{
			Type:      agent.EventTodoUpdate,
			Content:   string(encoded),
			Timestamp: time.Now(),
		})
	})
}

// SetCheckpointManager configures the shadow-git checkpoint manager for this worker.
func (w *ConversationWorker) SetCheckpointManager(mgr *checkpoint.Manager) {
	w.mu.Lock()
	w.checkpointMgr = mgr
	w.mu.Unlock()
}

// TodoStore returns the worker's live task checklist store.
func (w *ConversationWorker) TodoStore() *tools.TodoStore {
	return w.todoStore
}

// ConversationID returns the persisted conversation identifier owned by the worker.
func (w *ConversationWorker) ConversationID() string { return w.conversationID }

// Submission loads one accepted submission for this conversation.
func (w *ConversationWorker) Submission(ctx context.Context, id string) (*persistence.SubmissionRecord, error) {
	return w.store.GetSubmission(ctx, w.conversationID, id)
}

// SessionRecord loads the persistent session row that backs this conversation.
func (w *ConversationWorker) SessionRecord(ctx context.Context) (*persistence.SessionRecord, error) {
	return w.store.GetSession(ctx, w.conversationID)
}

// State reports the conversation's externally visible runtime state.
func (w *ConversationWorker) State() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.pendingApproval != nil {
		return "awaiting_approval"
	}
	if w.active && !w.currentTerminalSent {
		return "running"
	}
	return "idle"
}

// SetOnIdle registers a callback invoked when the worker becomes idle.
func (w *ConversationWorker) SetOnIdle(fn func()) { w.mu.Lock(); w.onIdle = fn; w.mu.Unlock() }

// Start starts processing the persisted initial submission.
func (w *ConversationWorker) Start(first *persistence.SubmissionRecord) error {
	if first == nil || first.SubmissionID == "" || first.TurnID == nil || *first.TurnID == "" {
		return errors.New("conversation worker requires its persisted first submission and turn ID")
	}
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return errors.New("conversation worker is closed")
	}
	w.queue = append(w.queue, first)
	w.pending[first.SubmissionID] = struct{}{}
	w.runStarted = true
	w.mu.Unlock()
	go w.run()
	w.signalQueue()
	return nil
}

// StartIdle restores a resident conversation with no queued submissions.
func (w *ConversationWorker) StartIdle() error {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return errors.New("conversation worker is closed")
	}
	w.runStarted = true
	w.idleNotifyPending = true
	w.mu.Unlock()
	go w.run()
	return nil
}

// StartRestored starts the worker with its durable queued submissions restored.
func (w *ConversationWorker) StartRestored(submissions []*persistence.SubmissionRecord) error {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return errors.New("conversation worker is closed")
	}
	for _, submission := range submissions {
		if submission.Status != persistence.SubmissionQueued && submission.Status != persistence.SubmissionSteerPending {
			continue
		}
		if _, exists := w.pending[submission.SubmissionID]; exists {
			continue
		}
		w.pending[submission.SubmissionID] = struct{}{}
		if submission.Mode == persistence.SubmissionSteer {
			w.queue = append([]*persistence.SubmissionRecord{submission}, w.queue...)
		} else {
			w.queue = append(w.queue, submission)
		}
	}
	// Preserve FIFO within each mode while restoring steering ahead of queued work.
	sort.SliceStable(w.queue, func(i, j int) bool {
		if w.queue[i].Mode != w.queue[j].Mode {
			return w.queue[i].Mode == persistence.SubmissionSteer
		}
		return w.queue[i].Sequence < w.queue[j].Sequence
	})
	w.runStarted = true
	w.idleNotifyPending = len(w.queue) == 0
	w.mu.Unlock()
	go w.run()
	w.signalQueue()
	return nil
}

func (w *ConversationWorker) signalQueue() {
	select {
	case w.queueWake <- struct{}{}:
	default:
	}
}

func (w *ConversationWorker) run() {
	defer func() {
		w.mu.Lock()
		w.active = false
		w.currentTurn = ""
		w.currentTurnCtx = nil
		w.currentCancel = nil
		w.mu.Unlock()
		w.cleanupOnce.Do(func() {
			w.stopCacheKeepalive()
			w.outputStore.clear()
			if w.cleanup != nil {
				w.cleanup()
			}
		})
		w.doneOnce.Do(func() { close(w.done) })
	}()
	for {
		w.mu.Lock()
		if w.closed || w.ctx.Err() != nil {
			w.mu.Unlock()
			return
		}
		if w.executionBlocked != "" {
			var idle func()
			if len(w.queue) == 0 && w.idleNotifyPending {
				idle = w.onIdle
				w.idleNotifyPending = false
			}
			w.active = false
			w.mu.Unlock()
			if idle != nil {
				go idle()
			}
			select {
			case <-w.queueWake:
				continue
			case <-w.ctx.Done():
				return
			}
		}
		if len(w.queue) == 0 {
			notifyIdle := w.active || w.idleNotifyPending
			idle := w.onIdle
			w.idleNotifyPending = false
			w.active = false
			w.mu.Unlock()
			if notifyIdle && idle != nil {
				go idle()
			}
			select {
			case <-w.queueWake:
				continue
			case <-w.ctx.Done():
				return
			}
		}
		sub := w.queue[0]
		w.queue = w.queue[1:]
		delete(w.pending, sub.SubmissionID)
		turnID := ""
		if sub.TurnID != nil {
			turnID = *sub.TurnID
		}
		if turnID == "" {
			turnID = generateWorkerID("turn")
		}
		turnCtx, cancelTurn := context.WithCancel(w.ctx)
		w.active, w.currentTurn, w.currentCancel = true, turnID, cancelTurn
		w.currentTurnCtx = turnCtx
		w.currentTerminalSent = false
		w.mu.Unlock()

		w.capturePreTurnCheckpoint(turnCtx, turnID, sub.Prompt)
		answer, runErr := w.runtime.RunTurn(turnCtx, sub.SubmissionID, turnID)
		cancelTurn()
		w.mu.Lock()
		hasTerminal := w.currentTerminalSent
		w.mu.Unlock()
		if !hasTerminal {
			final := agent.Event{Type: agent.EventFinished, Content: answer, Timestamp: time.Now()}
			if runErr != nil {
				final.Type = agent.EventError
				final.Content = runErr.Error()
			}
			w.emit(final, true)
		}
		w.mu.Lock()
		w.currentTurn = ""
		w.currentTurnCtx = nil
		w.currentCancel = nil
		w.mu.Unlock()
	}
}

// Submit persists the prompt before queueing it. Steers arriving during a turn
// are staged for the next model-input boundary; when idle they run ahead of queued work.
func (w *ConversationWorker) Submit(ctx context.Context, submission *persistence.SubmissionRecord) (*persistence.SubmissionRecord, bool, error) {
	if submission == nil || submission.ConversationID != w.conversationID {
		return nil, false, errors.New("submission targets a different conversation")
	}
	if submission.Mode == "" {
		submission.Mode = persistence.SubmissionQueue
	}
	if submission.Mode != persistence.SubmissionQueue && submission.Mode != persistence.SubmissionSteer {
		return nil, false, fmt.Errorf("unsupported submission mode %q", submission.Mode)
	}
	rawPrompt := submission.Prompt
	w.eventMu.Lock()
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		w.eventMu.Unlock()
		return nil, false, errors.New("conversation worker was evicted")
	}
	if w.executionBlocked != "" {
		reason := w.executionBlocked
		w.mu.Unlock()
		w.eventMu.Unlock()
		return nil, false, fmt.Errorf("conversation execution is blocked: %s", reason)
	}
	_, lookupErr := w.store.GetSubmission(ctx, w.conversationID, submission.SubmissionID)
	existing := lookupErr == nil
	if lookupErr != nil && !errors.Is(lookupErr, persistence.ErrSubmissionNotFound) {
		w.mu.Unlock()
		w.eventMu.Unlock()
		return nil, false, lookupErr
	}
	submission.TurnID = nil
	accepted, err := w.store.AdmitSubmission(ctx, submission)
	if err != nil {
		w.mu.Unlock()
		w.eventMu.Unlock()
		return nil, false, err
	}
	_, pending := w.pending[accepted.SubmissionID]
	if !pending && (accepted.Status == persistence.SubmissionQueued || accepted.Status == persistence.SubmissionSteerPending) {
		w.pending[accepted.SubmissionID] = struct{}{}
		w.runtime.SetPromptOverride(accepted.SubmissionID, rawPrompt)
		if accepted.Mode == persistence.SubmissionSteer && w.active && w.currentTurn != "" && !w.currentTerminalSent {
			w.pendingSteers = append(w.pendingSteers, accepted)
		} else if accepted.Mode == persistence.SubmissionSteer {
			w.queue = append([]*persistence.SubmissionRecord{accepted}, w.queue...)
		} else {
			w.queue = append(w.queue, accepted)
		}
		if !w.active || w.currentTerminalSent || accepted.Mode == persistence.SubmissionQueue {
			sort.SliceStable(w.queue, func(i, j int) bool {
				if w.queue[i].Mode != w.queue[j].Mode {
					return w.queue[i].Mode == persistence.SubmissionSteer
				}
				return w.queue[i].Sequence < w.queue[j].Sequence
			})
			w.signalQueue()
		}
	}
	w.mu.Unlock()
	var staged []sequencedEvent
	if !existing && !pending {
		evt := agent.Event{Type: agent.EventSubmissionAccepted, Step: int(accepted.Sequence), Content: accepted.Prompt, HistoryRevision: accepted.HistoryRevision, Timestamp: time.Now()}
		if item, sequenceErr := w.sequenceLocked(evt, false); sequenceErr == nil {
			staged = append(staged, item)
			w.lastDurableSequence = item.sequence
		}
	}
	w.eventMu.Unlock()
	w.broadcast(staged)
	return accepted, existing || pending, nil
}

// UpdateQueuedPrompt replaces a queued submission without changing its place or delivery mode.
func (w *ConversationWorker) UpdateQueuedPrompt(ctx context.Context, submissionID, prompt string) (*persistence.SubmissionRecord, error) {
	w.eventMu.Lock()
	defer w.eventMu.Unlock()
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed {
		return nil, errors.New("conversation worker was evicted")
	}
	record, err := w.store.UpdateQueuedSubmissionPrompt(ctx, w.conversationID, submissionID, prompt)
	if err != nil {
		return nil, err
	}
	for _, queued := range w.queue {
		if queued.SubmissionID == submissionID {
			queued.Prompt = record.Prompt
			queued.PayloadFingerprint = record.PayloadFingerprint
		}
	}
	for _, pending := range w.pendingSteers {
		if pending.SubmissionID == submissionID {
			pending.Prompt = record.Prompt
			pending.PayloadFingerprint = record.PayloadFingerprint
		}
	}
	w.runtime.SetPromptOverride(submissionID, prompt)
	return record, nil
}

// beforeModelRequest attaches staged steer prompts after the previous durable
// step has committed and before the next provider request compiles its messages.
func (w *ConversationWorker) beforeModelRequest(ctx context.Context, conversationID, turnID string, historySession *history.Session, step int) error {
	if conversationID != w.conversationID || turnID == "" || historySession == nil {
		return errors.New("steering boundary does not match active conversation turn")
	}
	w.eventMu.Lock()
	w.mu.Lock()
	if !w.active || w.currentTurn != turnID {
		w.mu.Unlock()
		w.eventMu.Unlock()
		return errors.New("steering boundary is no longer active")
	}
	w.mu.Unlock()
	if len(w.pendingSteers) == 0 {
		w.eventMu.Unlock()
		return nil
	}
	pending := append([]*persistence.SubmissionRecord(nil), w.pendingSteers...)
	w.pendingSteers = nil
	var staged []sequencedEvent
	var boundaryErr error
	for i, steer := range pending {
		prompt, ok := w.runtime.PromptOverride(steer.SubmissionID)
		if !ok {
			prompt = steer.Prompt
		}
		applied, err := w.store.ApplySubmission(ctx, w.conversationID, steer.SubmissionID, turnID, max(step-1, 0))
		if err != nil {
			w.pendingSteers = append(pending[i:], w.pendingSteers...)
			boundaryErr = err
			break
		}
		if err := w.runtime.ApplySteerPrompt(steer.SubmissionID, prompt); err != nil {
			// The durable attachment is recoverable from the applied step on resume.
			boundaryErr = err
			break
		}
		w.attachedSteers[turnID] = append(w.attachedSteers[turnID], steer.SubmissionID)
		evt := agent.Event{Type: agent.EventSubmissionApplied, Step: max(step-1, 0), Content: applied.Prompt, HistoryRevision: applied.AppliedHistoryRevision, Timestamp: time.Now()}
		item, sequenceErr := w.sequenceLocked(evt, false)
		if sequenceErr != nil {
			boundaryErr = sequenceErr
			break
		}
		w.lastDurableSequence = item.sequence
		staged = append(staged, item)
	}
	w.eventMu.Unlock()
	w.broadcast(staged)
	return boundaryErr
}

// IsActive reports whether the worker is executing a conversation turn.
func (w *ConversationWorker) IsActive() bool { w.mu.Lock(); defer w.mu.Unlock(); return w.active }

// SetExecutionBlocked pauses restored work until missing ephemeral settings are supplied.
func (w *ConversationWorker) SetExecutionBlocked(reason string) {
	w.mu.Lock()
	w.executionBlocked = reason
	w.mu.Unlock()
	w.signalQueue()
}

// ExecutionBlocked reports why a restored worker cannot execute queued prompts.
func (w *ConversationWorker) ExecutionBlocked() string {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.executionBlocked
}

// ReplaceBlockedExecution installs a newly configured engine/runtime on a blocked idle worker.
func (w *ConversationWorker) ReplaceBlockedExecution(engine *agent.Engine, runtime *agent.ConversationRuntime, cleanup func()) error {
	if engine == nil || runtime == nil {
		return errors.New("replacement conversation execution requires an engine and runtime")
	}
	w.mu.Lock()
	if w.executionBlocked == "" || w.active || w.closed {
		w.mu.Unlock()
		return errors.New("conversation worker is not blocked and idle")
	}
	previousCleanup := w.cleanup
	w.engine, w.runtime, w.cleanup = engine, runtime, cleanup
	w.executionBlocked = ""
	w.attachTodoTool(engine)
	w.attachAskUserTool(engine)
	engine.SetToolInterceptor(w.interceptTool)
	engine.SetConversationCommitHook(w.commitWithEvents)
	engine.SetConversationBoundaryHook(w.beforeModelRequest)
	runtime.SetApplySubmissionHook(w.applySubmission)
	runtime.SetTurnOutcomeHook(w.finishTurn)
	w.mu.Unlock()
	w.startCacheKeepalive(engine)
	if previousCleanup != nil {
		previousCleanup()
	}
	w.signalQueue()
	return nil
}

// IsController reports whether c currently controls this conversation.
func (w *ConversationWorker) IsController(c ClientConn) bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.controller == c
}

// Attach registers a client, optionally transfers control, and replays retained events.
func (w *ConversationWorker) Attach(c ClientConn, epoch string, after uint64, takeControl bool) (string, bool, error) {
	w.eventMu.Lock()
	w.mu.Lock()
	role := "observer"
	if takeControl || w.controller == nil {
		w.controller = c
		role = "controller"
		if w.pendingAskUser != nil && w.pendingAskUser.attached != nil {
			select {
			case w.pendingAskUser.attached <- struct{}{}:
			default:
			}
		}
	}
	gap := epoch != "" && epoch != w.workerEpoch
	var replay []sequencedEvent
	if !gap {
		for _, item := range w.ring.ReplayAfter(after) {
			msg, err := createConversationEventNotification(w.conversationID, w.workerEpoch, item.EventID, item.TurnID, item.Event, item.Terminal)
			if err == nil {
				replay = append(replay, sequencedEvent{sequence: item.EventID, message: msg})
			}
		}
	}
	w.subscribers[c] = struct{}{}
	w.replaying[c] = nil
	w.mu.Unlock()
	w.eventMu.Unlock()
	for _, event := range replay {
		if err := c.SendWithTimeout(event.message, time.Second); err != nil {
			w.Detach(c)
			return role, true, err
		}
	}
	for {
		w.eventMu.Lock()
		buffered := w.replaying[c]
		w.replaying[c] = nil
		if len(buffered) == 0 {
			delete(w.replaying, c)
			w.eventMu.Unlock()
			break
		}
		w.eventMu.Unlock()
		for _, event := range buffered {
			if err := c.SendWithTimeout(event.message, time.Second); err != nil {
				w.Detach(c)
				return role, true, err
			}
		}
	}
	for _, pending := range w.pendingPermissionForController(c) {
		if err := sendPermissionRequest(c, pending); err != nil {
			w.Detach(c)
			return role, true, err
		}
	}
	for _, pending := range w.pendingAskUserForController(c) {
		if err := sendAskUserRequest(c, pending); err != nil {
			w.Detach(c)
			return role, true, err
		}
	}
	return role, gap, nil
}

// Sync captures the durable transcript revision and event watermark for a client.
func (w *ConversationWorker) Sync(ctx context.Context, params protocol.ConversationSyncParams, conn ClientConn) (*protocol.ConversationSyncResult, string, error) {
	var pageCursor *conversationPageToken
	if params.PageToken != "" {
		var err error
		pageCursor, err = decodeConversationPageToken(params.PageToken, w.conversationID, params.HistoryRevision)
		if err != nil {
			return nil, "", err
		}
	}
	w.eventMu.Lock()
	w.mu.Lock()
	role := "observer"
	if conn != nil {
		if w.controller == nil {
			w.controller = conn
			if w.pendingAskUser != nil && w.pendingAskUser.attached != nil {
				select {
				case w.pendingAskUser.attached <- struct{}{}:
				default:
				}
			}
		}
		if w.controller == conn {
			role = "controller"
		}
		w.subscribers[conn] = struct{}{}
	}
	active := w.active && !w.currentTerminalSent
	epoch := w.workerEpoch
	turnID := w.currentTurn
	if !active {
		turnID = ""
	}
	lastDurableSequence := w.lastDurableSequence
	executionBlocked := w.executionBlocked
	var pendingApprovals []protocol.PermissionRequestNotification
	var pendingAskUsers []protocol.AskUserRequestNotification
	if conn != nil && w.controller == conn {
		if w.pendingApproval != nil && !w.pendingApproval.responded {
			pendingApprovals = []protocol.PermissionRequestNotification{boundedPermissionRequest(w.pendingApproval.request)}
		}
		if w.pendingAskUser != nil && !w.pendingAskUser.responded {
			pendingAskUsers = []protocol.AskUserRequestNotification{w.pendingAskUser.request}
		}
	}
	w.mu.Unlock()
	revision := params.HistoryRevision
	if pageCursor != nil {
		revision = pageCursor.Revision
	}
	watermark := w.ring.Watermark()
	if revision == 0 {
		var err error
		revision, err = w.store.GetHistoryRevision(ctx, w.conversationID)
		if err != nil {
			w.eventMu.Unlock()
			return nil, "", err
		}
	}
	// Event sequence, subscriber registration, and history revision are captured
	// while all revision-advancing worker writes are excluded. Page reads happen
	// after releasing this ordering lock and remain pinned to the captured revision.
	w.eventMu.Unlock()
	pageSize := params.PageSize
	if pageSize <= 0 {
		pageSize = 50
	}
	if pageSize > 100 {
		pageSize = 100
	}
	var after *persistence.TranscriptOrderKey
	if pageCursor != nil {
		after = &pageCursor.After
	}
	keyLimit := pageSize + 1
	submissionKeys, err := w.store.ListSubmissionPageKeys(ctx, w.conversationID, revision, after, keyLimit)
	if err != nil {
		return nil, "", err
	}
	turnKeys, err := w.store.ListTurnPageKeys(ctx, w.conversationID, revision, after, keyLimit)
	if err != nil {
		return nil, "", err
	}
	keys := append(submissionKeys, turnKeys...)
	sort.Slice(keys, func(i, j int) bool { return compareTranscriptOrder(keys[i].Order, keys[j].Order) < 0 })
	keys, hasMore := selectTranscriptPage(keys, pageSize)
	pageEntries, err := w.store.LoadTranscriptPage(ctx, w.conversationID, revision, keys)
	if err != nil {
		return nil, "", err
	}

	var turnStates []protocol.ConversationTurnState
	if !params.OmitTurns {
		conversationTurns, err := w.store.ListConversationTurns(ctx, w.conversationID)
		if err != nil {
			return nil, "", err
		}
		turnStates = make([]protocol.ConversationTurnState, 0, len(conversationTurns))
		for _, turn := range conversationTurns {
			if turn.HistoryRevision <= revision {
				turnStates = append(turnStates, toConversationTurnState(turn))
			}
		}
	}
	var targetSubmission *protocol.ConversationSubmissionState
	if params.TargetSubmissionID != "" {
		submission, targetErr := w.store.GetSubmission(ctx, w.conversationID, params.TargetSubmissionID)
		if targetErr != nil && !errors.Is(targetErr, persistence.ErrSubmissionNotFound) {
			return nil, "", targetErr
		}
		if submission != nil {
			targetSubmission = &protocol.ConversationSubmissionState{SubmissionID: submission.SubmissionID, Status: string(submission.Status)}
			if submission.TurnID != nil {
				targetSubmission.TurnID = *submission.TurnID
			}
		}
	}
	var targetTurn *protocol.ConversationTurnState
	if params.TargetTurnID != "" {
		turn, targetErr := w.store.GetConversationTurn(ctx, w.conversationID, params.TargetTurnID)
		if targetErr != nil {
			return nil, "", targetErr
		}
		if turn != nil {
			state := toConversationTurnState(turn)
			targetTurn = &state
		}
	}
	state := "idle"
	if active {
		state = "running"
	}
	if len(pendingApprovals) > 0 {
		state = "awaiting_approval"
	}
	earliest := w.ring.EarliestID()
	cursorTooOld := earliest > 0 && params.AfterSequence < earliest-1
	incomplete := (params.WorkerEpoch != "" && params.WorkerEpoch != epoch) || cursorTooOld || params.AfterSequence > watermark || watermark > lastDurableSequence
	if active && turnID != "" && len(pendingApprovals) == 0 {
		state = "running"
	}
	makeResult := func(transcript []protocol.ConversationTranscriptEntry, after persistence.TranscriptOrderKey, more bool) *protocol.ConversationSyncResult {
		next := ""
		if more {
			next = encodeConversationPageToken(w.conversationID, revision, after)
		}
		return &protocol.ConversationSyncResult{
			ConversationID: w.conversationID, Role: role, WorkerEpoch: epoch, EventWatermark: watermark,
			HistoryRevision: revision, State: state, ActiveTurnID: turnID, Transcript: transcript, Turns: turnStates, NextPageToken: next,
			PendingApprovals: pendingApprovals, PendingAskUsers: pendingAskUsers, OutputIncomplete: incomplete, ExecutionBlocked: executionBlocked,
			TargetSubmission: targetSubmission, TargetTurn: targetTurn, OmitTurns: params.OmitTurns,
		}
	}
	transcript := make([]protocol.ConversationTranscriptEntry, 0, len(pageEntries))
	var lastKey persistence.TranscriptOrderKey
	more := hasMore
	for i, pageEntry := range pageEntries {
		var entry protocol.ConversationTranscriptEntry
		if pageEntry.Submission != nil {
			submission := pageEntry.Submission
			entry = protocol.ConversationTranscriptEntry{
				SubmissionID: submission.SubmissionID, TurnID: dereferenceString(submission.TurnID), Role: "user",
				Mode: string(submission.Mode), Status: string(submission.Status), Content: submission.Prompt,
				CreatedAt: submission.CreatedAt.UTC().Format(time.RFC3339Nano),
			}
		} else if pageEntry.Turn != nil {
			turn := pageEntry.Turn
			activities, omitted := conversationActivities(turn.ToolCalls)
			entry = protocol.ConversationTranscriptEntry{
				TurnID: turn.ConversationTurnID, StepNumber: turn.StepNumber, Role: turn.Role, Content: turn.Content,
				CreatedAt: turn.CreatedAt.UTC().Format(time.RFC3339Nano), Activities: activities, ActivitiesOmitted: omitted,
			}
		}
		moreAfter := hasMore || i < len(pageEntries)-1
		afterKey := pageEntry.Key.Order
		candidate := append(append([]protocol.ConversationTranscriptEntry(nil), transcript...), entry)
		if conversationSyncFrameSize(makeResult(candidate, afterKey, moreAfter)) <= protocol.DefaultMaxMessageSize {
			transcript = candidate
			lastKey = afterKey
			continue
		}
		bounded, ok := boundTranscriptEntry(entry, func(candidateEntry protocol.ConversationTranscriptEntry) bool {
			boundedPage := append(append([]protocol.ConversationTranscriptEntry(nil), transcript...), candidateEntry)
			return conversationSyncFrameSize(makeResult(boundedPage, afterKey, moreAfter)) <= protocol.DefaultMaxMessageSize
		})
		if !ok {
			if len(transcript) == 0 {
				return nil, "", errors.New("conversation metadata exceeds maximum JSON-RPC frame size")
			}
			more = true
			break
		}
		transcript = append(transcript, bounded)
		lastKey = afterKey
	}
	result := makeResult(transcript, lastKey, more)
	if conversationSyncFrameSize(result) > protocol.DefaultMaxMessageSize {
		return nil, "", errors.New("conversation sync metadata exceeds maximum JSON-RPC frame size")
	}
	return result, role, nil
}

const (
	conversationActivityLimit       = 32
	conversationActivityIDSize      = 128
	conversationActivityToolSize    = 64
	conversationActivitySummarySize = 160
	conversationActivityOutputSize  = 1024
)

func conversationActivities(calls []persistence.ToolCallRecord) ([]protocol.ConversationActivity, int) {
	activities := make([]protocol.ConversationActivity, 0, min(len(calls), conversationActivityLimit))
	for _, call := range calls[:min(len(calls), conversationActivityLimit)] {
		output := persistence.SanitizeToolOutput(call.Result)
		truncated := len(output) > conversationActivityOutputSize
		if truncated {
			output = output[:utf8SafePrefix(output, conversationActivityOutputSize)] + " …[preview truncated]"
		}
		id := call.ID
		if len(id) > conversationActivityIDSize {
			id = ""
		}
		activities = append(activities, protocol.ConversationActivity{
			ID: id, Tool: boundedActivityText(call.Name, conversationActivityToolSize), Summary: toolActivitySummary(call.Name, call.Args),
			Output: output, OutputTruncated: truncated, ExitCode: call.ExitCode,
		})
	}
	return activities, max(0, len(calls)-len(activities))
}

func toConversationTurnState(turn *persistence.ConversationTurnRecord) protocol.ConversationTurnState {
	state := protocol.ConversationTurnState{
		TurnID: turn.TurnID, SubmissionID: turn.SubmissionID, Status: string(turn.Status),
		StartedAt: turn.StartedAt.UTC().Format(time.RFC3339Nano),
	}
	if turn.FinishedAt != nil {
		state.FinishedAt = turn.FinishedAt.UTC().Format(time.RFC3339Nano)
	}
	if turn.ErrorMessage != nil {
		state.Error = *turn.ErrorMessage
	}
	return state
}

func dereferenceString(value *string) string {
	if value == nil {
		return ""
	}
	return *value
}

func boundedActivityText(value string, limit int) string {
	if len(value) <= limit {
		return value
	}
	return value[:utf8SafePrefix(value, limit)]
}

func toolActivitySummary(tool, rawArgs string) string {
	var args map[string]any
	if json.Unmarshal([]byte(persistence.RedactJSON(rawArgs)), &args) != nil {
		return ""
	}
	var summary string
	if tool == "bash" {
		summary, _ = args["command"].(string)
		if line, _, found := strings.Cut(summary, "\n"); found && line != "" {
			summary = line + " …"
		}
	} else {
		for _, key := range []string{"path", "file_path", "directory", "query"} {
			if value, ok := args[key].(string); ok && value != "" {
				summary = value
				break
			}
		}
	}
	summary = strings.TrimSpace(persistence.RedactSecrets(summary))
	if len(summary) > conversationActivitySummarySize {
		summary = summary[:utf8SafePrefix(summary, conversationActivitySummarySize)] + "…"
	}
	return summary
}

func conversationSyncFrameSize(result *protocol.ConversationSyncResult) int {
	msg, err := protocol.NewResponse(strings.Repeat("x", 128), result)
	if err != nil {
		return protocol.DefaultMaxMessageSize + 1
	}
	encoded, err := protocol.EncodeMessage(msg)
	if err != nil {
		return protocol.DefaultMaxMessageSize + 1
	}
	return len(encoded)
}

const transcriptTruncationMarker = "…[content truncated to fit sync frame]"

func boundTranscriptEntry(entry protocol.ConversationTranscriptEntry, fits func(protocol.ConversationTranscriptEntry) bool) (protocol.ConversationTranscriptEntry, bool) {
	entry.ContentTruncated = true
	original := entry.Content
	low, high := 0, len(original)
	var best protocol.ConversationTranscriptEntry
	found := false
	for low <= high {
		mid := low + (high-low)/2
		prefixLength := utf8SafePrefix(original, mid)
		candidate := entry
		candidate.Content = original[:prefixLength] + transcriptTruncationMarker
		if fits(candidate) {
			best, found = candidate, true
			low = mid + 1
		} else {
			high = mid - 1
		}
	}
	return best, found
}

// Detach removes a client connection and releases its controller role if held.
func (w *ConversationWorker) Detach(c ClientConn) {
	w.eventMu.Lock()
	delete(w.replaying, c)
	w.mu.Lock()
	delete(w.subscribers, c)
	if w.controller == c {
		w.controller = nil
		if pending := w.pendingApproval; pending != nil && pending.detachedAt.IsZero() {
			pending.detachedAt = time.Now()
			pending.deadline = earlierTime(pending.deadline, time.Now().Add(w.detachedTimeout))
			select {
			case pending.disconnected <- struct{}{}:
			default:
			}
		}
	}
	w.mu.Unlock()
	w.eventMu.Unlock()
}

// Interrupt cancels the active turn only when turnID matches it.
func (w *ConversationWorker) Interrupt(turnID string) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.active || w.currentTurn != turnID {
		return errors.New("turn is not active")
	}
	if w.currentCancel == nil {
		return errors.New("turn cancellation is not available")
	}
	w.currentCancel()
	return nil
}

// RequestPermission waits for a decision from the current conversation controller.
// The request remains worker-local so reconnect can replay it, while the active
// turn keeps the worker pinned against idle eviction.
func (w *ConversationWorker) RequestPermission(tool string, args map[string]any) (bool, error) {
	response, err := w.requestPermission(w.currentTurnContext(), tool, args)
	if err != nil {
		return false, err
	}
	return response.Decision == protocol.DecisionAllowOnce || response.Decision == protocol.DecisionAllowSession, nil
}

func (w *ConversationWorker) currentTurnContext() context.Context {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.currentTurnCtx
}

func (w *ConversationWorker) interceptTool(ctx context.Context, tool string, raw json.RawMessage) (bool, json.RawMessage, error) {
	args, canonicalArgs, err := agent.ApprovalArguments(tool, raw)
	if err != nil {
		return false, nil, err
	}
	response, err := w.requestPermission(ctx, tool, args)
	if err != nil {
		return false, nil, err
	}
	if response.Decision == protocol.DecisionDeny {
		return false, nil, &agent.ToolDeniedError{Reason: response.DenialReason}
	}
	if response.ModifiedArguments == nil {
		if tool == "bash" {
			return true, canonicalArgs, nil
		}
		return true, nil, nil
	}
	modified, err := json.Marshal(*response.ModifiedArguments)
	if err != nil {
		return false, nil, fmt.Errorf("encode modified %s arguments: %w", tool, err)
	}
	if tool == "bash" {
		command, err := tools.ParseBashCommand(modified)
		if err != nil {
			return false, nil, fmt.Errorf("decode modified bash arguments: %w", err)
		}
		canonicalMap := map[string]any{"command": command}
		if bg, ok := (*response.ModifiedArguments)["background"]; ok {
			canonicalMap["background"] = bg
		} else if bg, ok := args["background"]; ok {
			canonicalMap["background"] = bg
		}
		if timeout, ok := (*response.ModifiedArguments)["timeout"]; ok {
			canonicalMap["timeout"] = timeout
		} else if timeout, ok := args["timeout"]; ok {
			canonicalMap["timeout"] = timeout
		}
		canonical, err := json.Marshal(canonicalMap)
		if err != nil {
			return false, nil, fmt.Errorf("encode modified bash arguments: %w", err)
		}
		return true, canonical, nil
	}
	return true, modified, nil
}

func (w *ConversationWorker) requestPermission(ctx context.Context, tool string, args map[string]any) (protocol.PermissionRespondParams, error) {
	w.mu.Lock()
	if !w.active || w.currentTurn == "" || w.currentTurnCtx == nil || ctx == nil {
		w.mu.Unlock()
		return protocol.PermissionRespondParams{}, errors.New("permission request requires an active conversation turn")
	}
	if ctx.Err() != nil {
		w.mu.Unlock()
		return protocol.PermissionRespondParams{}, ctx.Err()
	}
	workspaceDir := w.workspaceDir
	w.mu.Unlock()

	// Evaluate persistent permission rules (deny -> ask -> allow) before session cache or interactive prompt.
	if rules, err := policy.LoadRules(workspaceDir); err == nil {
		target := toolPermissionTarget(tool, args)
		switch rules.Evaluate(tool, target) {
		case policy.DecisionDeny:
			return protocol.PermissionRespondParams{
				Decision:     protocol.DecisionDeny,
				DenialReason: fmt.Sprintf("denied by permission rule for %s", tool),
			}, nil
		case policy.DecisionAllow:
			return protocol.PermissionRespondParams{
				Decision: protocol.DecisionAllowOnce,
			}, nil
		}
	}

	w.mu.Lock()
	if !w.active || w.currentTurn == "" || w.currentTurnCtx == nil || ctx == nil {
		w.mu.Unlock()
		return protocol.PermissionRespondParams{}, errors.New("permission request requires an active conversation turn")
	}
	if ctx.Err() != nil {
		w.mu.Unlock()
		return protocol.PermissionRespondParams{}, ctx.Err()
	}
	if w.sessionToolIsAllowedLocked(tool, args) {
		w.mu.Unlock()
		return protocol.PermissionRespondParams{Decision: protocol.DecisionAllowOnce}, nil
	}
	if w.pendingApproval != nil {
		w.mu.Unlock()
		return protocol.PermissionRespondParams{}, errors.New("conversation already has a pending permission request")
	}
	req := protocol.PermissionRequestNotification{
		RequestID: generateWorkerID("permission"), SessionID: w.conversationID, ConversationID: w.conversationID,
		TurnID: w.currentTurn, Tool: tool, Arguments: args,
	}
	now := time.Now()
	pending := &pendingConversationApproval{
		request: req, result: make(chan protocol.PermissionRespondParams, 1), disconnected: make(chan struct{}, 1),
		deadline: now.Add(w.approvalTimeout),
	}
	controller := w.controller
	if controller == nil {
		pending.detachedAt = now
		pending.deadline = earlierTime(pending.deadline, now.Add(w.detachedTimeout))
	}
	w.pendingApproval = pending
	deadline := pending.deadline
	w.mu.Unlock()

	if controller != nil {
		if err := sendPermissionRequest(controller, req); err != nil {
			w.Detach(controller)
		}
	}
	timer := time.NewTimer(time.Until(deadline))
	defer timer.Stop()
	select {
	case response := <-pending.result:
		w.mu.Lock()
		if err := ctx.Err(); err != nil {
			if w.pendingApproval == pending {
				w.pendingApproval = nil
			}
			w.mu.Unlock()
			return protocol.PermissionRespondParams{}, err
		}
		if w.pendingApproval == pending {
			w.pendingApproval = nil
			w.cacheSessionApprovalLocked(tool, args, response)
			w.mu.Unlock()
			return response, nil
		}
		w.mu.Unlock()
		return protocol.PermissionRespondParams{}, errors.New("permission request is no longer pending")
	case <-ctx.Done():
		w.clearPendingApproval(pending)
		return protocol.PermissionRespondParams{}, ctx.Err()
	case <-pending.disconnected:
		w.mu.Lock()
		deadline := pending.deadline
		w.mu.Unlock()
		resetTimer(timer, time.Until(deadline))
		select {
		case response := <-pending.result:
			w.mu.Lock()
			if err := ctx.Err(); err != nil {
				if w.pendingApproval == pending {
					w.pendingApproval = nil
				}
				w.mu.Unlock()
				return protocol.PermissionRespondParams{}, err
			}
			if w.pendingApproval == pending {
				w.pendingApproval = nil
				w.cacheSessionApprovalLocked(tool, args, response)
				w.mu.Unlock()
				return response, nil
			}
			w.mu.Unlock()
			return protocol.PermissionRespondParams{}, errors.New("permission request is no longer pending")
		case <-ctx.Done():
			w.clearPendingApproval(pending)
			return protocol.PermissionRespondParams{}, ctx.Err()
		case <-timer.C:
			return w.expireApproval(ctx, pending)
		}
	case <-timer.C:
		return w.expireApproval(ctx, pending)
	}
}

func (w *ConversationWorker) clearPendingApproval(pending *pendingConversationApproval) {
	w.mu.Lock()
	if w.pendingApproval == pending {
		w.pendingApproval = nil
	}
	w.mu.Unlock()
}

func (w *ConversationWorker) expireApproval(ctx context.Context, pending *pendingConversationApproval) (protocol.PermissionRespondParams, error) {
	w.mu.Lock()
	defer w.mu.Unlock()
	if err := ctx.Err(); err != nil {
		if w.pendingApproval == pending {
			w.pendingApproval = nil
		}
		return protocol.PermissionRespondParams{}, err
	}
	if w.pendingApproval == pending && pending.responded {
		select {
		case response := <-pending.result:
			w.pendingApproval = nil
			w.cacheSessionApprovalLocked(pending.request.Tool, pending.request.Arguments, response)
			return response, nil
		default:
		}
	}
	if w.pendingApproval == pending {
		w.pendingApproval = nil
	}
	return protocol.PermissionRespondParams{}, errors.New("tool approval timed out")
}

func resetTimer(timer *time.Timer, delay time.Duration) {
	if !timer.Stop() {
		select {
		case <-timer.C:
		default:
		}
	}
	if delay < 0 {
		delay = 0
	}
	timer.Reset(delay)
}

func (w *ConversationWorker) sessionToolIsAllowedLocked(tool string, args map[string]any) bool {
	if tool == "bash" {
		command, _ := args["command"].(string)
		if command == "" {
			return false
		}
		if _, ok := w.sessionBashAllow[command]; ok {
			return true
		}
		for pattern := range w.sessionBashAllow {
			if agent.MatchBashCommandPattern(pattern, command) {
				return true
			}
		}
		return false
	}
	_, ok := w.sessionToolAllow[tool]
	return ok && w.isReadOnlyToolLocked(tool)
}

func (w *ConversationWorker) isReadOnlyToolLocked(toolName string) bool {
	if isReadOnlyTool(toolName) {
		return true
	}
	if w.engine != nil && w.engine.Registry() != nil {
		if tool, ok := w.engine.Registry().Get(toolName); ok {
			if ro, ok := tool.(interface{ ReadOnly() bool }); ok {
				return ro.ReadOnly()
			}
			if ro, ok := tool.(interface{ IsReadOnly() bool }); ok {
				return ro.IsReadOnly()
			}
		}
	}
	return false
}

func isReadOnlyTool(tool string) bool {
	switch tool {
	case "read_file", "list_directory", "search_files", "glob", "load_skill", "recall_sessions",
		"lsp_diagnostics", "lsp_definition", "lsp_references", "lsp_hover":
		return true
	default:
		return false
	}
}

func (w *ConversationWorker) cacheSessionApprovalLocked(tool string, args map[string]any, response protocol.PermissionRespondParams) {
	if response.Decision != protocol.DecisionAllowSession {
		return
	}
	if tool == "bash" {
		pattern := strings.TrimSpace(response.CommandPattern)
		if pattern == "" {
			pattern, _ = args["command"].(string)
		}
		if pattern != "" {
			if w.sessionBashAllow == nil {
				w.sessionBashAllow = make(map[string]struct{})
			}
			w.sessionBashAllow[pattern] = struct{}{}
		}
	} else if w.isReadOnlyToolLocked(tool) {
		if w.sessionToolAllow == nil {
			w.sessionToolAllow = make(map[string]struct{})
		}
		w.sessionToolAllow[tool] = struct{}{}
	}
}

// RespondPermission applies a controller's decision to the exact active request.
func (w *ConversationWorker) RespondPermission(conn ClientConn, params protocol.PermissionRespondParams) error {
	if params.Decision != protocol.DecisionAllowOnce && params.Decision != protocol.DecisionAllowSession && params.Decision != protocol.DecisionDeny {
		return errors.New("permission decision must be allow_once, allow_session, or deny")
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if conn == nil || w.controller != conn {
		return errors.New("only the current conversation controller may respond to permission requests")
	}
	pending := w.pendingApproval
	if !w.active || w.currentTurn != params.TurnID || pending == nil || pending.responded ||
		pending.request.RequestID != params.RequestID || pending.request.TurnID != params.TurnID {
		return errors.New("no pending permission request matching conversation turn and request ID")
	}
	if w.currentTurnCtx == nil || w.currentTurnCtx.Err() != nil {
		return errors.New("conversation turn is no longer active")
	}
	if time.Now().After(pending.deadline) {
		return errors.New("permission request has expired")
	}
	if params.Decision != protocol.DecisionAllowOnce && params.ModifiedArguments != nil {
		return errors.New("modified arguments can only be approved once")
	}
	if params.Decision == protocol.DecisionAllowSession {
		if pending.request.Tool == "bash" {
			command, _ := pending.request.Arguments["command"].(string)
			if command == "" {
				return errors.New("cannot authorize an empty bash command for the session")
			}
			if params.CommandPattern == "" {
				params.CommandPattern = command
			} else if err := agent.ValidateBashCommandPattern(params.CommandPattern, command); err != nil {
				return err
			}
		} else if !w.isReadOnlyToolLocked(pending.request.Tool) {
			return errors.New("session authorization is limited to read-only tools and bash commands")
		} else if params.CommandPattern != "" {
			return errors.New("command patterns apply only to bash session authorization")
		}
	}
	params.ConversationID = w.conversationID
	params.TurnID = pending.request.TurnID
	pending.responded = true
	select {
	case pending.result <- params:
		return nil
	default:
		pending.responded = false
		return errors.New("permission approval channel busy")
	}
}

func (w *ConversationWorker) pendingPermissionForController(conn ClientConn) []protocol.PermissionRequestNotification {
	w.mu.Lock()
	defer w.mu.Unlock()
	if conn == nil || w.controller != conn || w.pendingApproval == nil || w.pendingApproval.responded {
		return nil
	}
	return []protocol.PermissionRequestNotification{w.pendingApproval.request}
}

func sendPermissionRequest(conn ClientConn, req protocol.PermissionRequestNotification) error {
	msg, err := protocol.NewNotification(protocol.NotifyPermissionRequired, boundedPermissionRequest(req))
	if err != nil {
		return err
	}
	return conn.SendWithTimeout(msg, time.Second)
}

func boundedPermissionRequest(req protocol.PermissionRequestNotification) protocol.PermissionRequestNotification {
	msg, err := protocol.NewNotification(protocol.NotifyPermissionRequired, req)
	if err != nil {
		return req
	}
	encoded, err := protocol.EncodeMessage(msg)
	if err == nil && len(encoded) <= protocol.DefaultMaxMessageSize {
		return req
	}
	args, _ := json.Marshal(req.Arguments)
	req.Arguments = map[string]any{"preview": truncateForEvent(string(args), 16*1024)}
	return req
}

// Cancel requests cancellation of the worker and its active turn.
func (w *ConversationWorker) Cancel() { w.cancel() }

// EmitEvent adds a nonterminal engine event to the conversation stream.
func (w *ConversationWorker) EmitEvent(evt agent.Event) { w.emit(evt, false) }

func (w *ConversationWorker) sequenceLocked(evt agent.Event, terminal bool) (sequencedEvent, error) {
	w.mu.Lock()
	turnID := w.currentTurn
	if terminal && turnID != "" {
		w.currentTerminalSent = true
	}
	subs := make([]ClientConn, 0, len(w.subscribers))
	for c := range w.subscribers {
		subs = append(subs, c)
	}
	w.mu.Unlock()
	sequence := w.ring.PushWithIdentity(evt, terminal, turnID)
	msg, err := createConversationEventNotification(w.conversationID, w.workerEpoch, sequence, turnID, evt, terminal)
	if err != nil {
		return sequencedEvent{}, err
	}
	return sequencedEvent{sequence: sequence, message: msg, subscribers: subs}, nil
}

func (w *ConversationWorker) broadcast(events []sequencedEvent) {
	if len(events) == 0 {
		return
	}
	w.broadcastMu.Lock()
	defer w.broadcastMu.Unlock()
	for _, event := range events {
		w.pendingBroadcasts[event.sequence] = event
	}
	for {
		event, ok := w.pendingBroadcasts[w.nextBroadcast]
		if !ok {
			return
		}
		delete(w.pendingBroadcasts, w.nextBroadcast)
		w.nextBroadcast++
		for _, c := range event.subscribers {
			w.eventMu.Lock()
			if _, replaying := w.replaying[c]; replaying {
				w.replaying[c] = append(w.replaying[c], event)
				w.eventMu.Unlock()
				continue
			}
			w.eventMu.Unlock()
			if err := c.SendWithTimeout(event.message, time.Second); err != nil {
				w.Detach(c)
				_ = c.Close()
			}
		}
	}
}

func (w *ConversationWorker) emit(evt agent.Event, terminal bool) {
	if evt.Type == agent.EventToolResult && len(evt.ToolResult) > 256*1024 {
		stored := persistence.RedactSecrets(evt.ToolResult)
		ref, total, truncated := w.outputStore.put(stored)
		evt.OutputRef, evt.OutputBytes, evt.OutputTruncated = ref, total, truncated
		evt.ToolResult = boundedToolPreview(stored, 1024)
	}
	w.eventMu.Lock()
	item, err := w.sequenceLocked(evt, terminal)
	w.eventMu.Unlock()
	if err == nil {
		w.broadcast([]sequencedEvent{item})
	}
}

// commitWithEvents places revision-advancing writes and their corresponding
// event sequences in one per-conversation order. Network sends happen afterward.
func (w *ConversationWorker) commitWithEvents(commit func() error, events []agent.Event) error {
	w.eventMu.Lock()
	if commit != nil {
		if err := commit(); err != nil {
			w.eventMu.Unlock()
			return err
		}
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	revision, revisionErr := w.store.GetHistoryRevision(ctx, w.conversationID)
	cancel()
	if revisionErr != nil {
		w.eventMu.Unlock()
		return revisionErr
	}
	staged := make([]sequencedEvent, 0, len(events))
	for _, evt := range events {
		if evt.Type == agent.EventFinished {
			continue
		}
		evt.HistoryRevision = revision
		item, err := w.sequenceLocked(evt, false)
		if err != nil {
			w.eventMu.Unlock()
			return err
		}
		staged = append(staged, item)
		w.lastDurableSequence = item.sequence
	}
	w.eventMu.Unlock()
	w.broadcast(staged)
	return nil
}

func (w *ConversationWorker) applySubmission(apply func() (*persistence.SubmissionRecord, error)) (*persistence.SubmissionRecord, error) {
	w.eventMu.Lock()
	record, err := apply()
	var staged []sequencedEvent
	if err == nil {
		step := 0
		if record.AppliedAfterStep != nil {
			step = *record.AppliedAfterStep
		}
		evt := agent.Event{Type: agent.EventSubmissionApplied, Step: step, Content: record.Prompt, HistoryRevision: record.AppliedHistoryRevision, Timestamp: time.Now()}
		item, sequenceErr := w.sequenceLocked(evt, false)
		if sequenceErr != nil {
			err = sequenceErr
		} else {
			staged = append(staged, item)
			w.lastDurableSequence = item.sequence
		}
	}
	w.eventMu.Unlock()
	w.broadcast(staged)
	return record, err
}

func (w *ConversationWorker) finishTurn(turnID, answer string, _ persistence.SessionStatus, runErr error, commit func() error) error {
	w.eventMu.Lock()
	commitErr := commit()
	for _, submissionID := range w.attachedSteers[turnID] {
		if err := w.store.UpdateSubmissionStatus(context.Background(), w.conversationID, submissionID, persistence.SubmissionConsumed, turnID); err != nil && commitErr == nil {
			commitErr = err
		}
	}
	delete(w.attachedSteers, turnID)
	// If the active turn ended before another model boundary, promote staged
	// steers ahead of ordinary queued submissions for the next turn.
	if len(w.pendingSteers) > 0 {
		w.mu.Lock()
		w.queue = append(w.queue, w.pendingSteers...)
		w.pendingSteers = nil
		sort.SliceStable(w.queue, func(i, j int) bool {
			if w.queue[i].Mode != w.queue[j].Mode {
				return w.queue[i].Mode == persistence.SubmissionSteer
			}
			return w.queue[i].Sequence < w.queue[j].Sequence
		})
		w.mu.Unlock()
	}
	event := agent.Event{Type: agent.EventFinished, Content: answer, Timestamp: time.Now()}
	if runErr != nil {
		event.Type = agent.EventError
		event.Content = runErr.Error()
	}
	if commitErr != nil {
		event.Type = agent.EventError
		event.Content = commitErr.Error()
	}
	ctx, cancel := context.WithTimeout(context.Background(), time.Second)
	event.HistoryRevision, _ = w.store.GetHistoryRevision(ctx, w.conversationID)
	cancel()
	item, sequenceErr := w.sequenceLocked(event, true)
	if sequenceErr == nil && commitErr == nil {
		w.lastDurableSequence = item.sequence
	}
	w.eventMu.Unlock()
	if sequenceErr == nil {
		w.broadcast([]sequencedEvent{item})
	}
	if commitErr != nil {
		return commitErr
	}
	return sequenceErr
}

// Evict releases an idle worker and notifies its connected clients.
func (w *ConversationWorker) Evict() {
	w.mu.Lock()
	if w.evictionStarted || w.active {
		w.mu.Unlock()
		return
	}
	w.closed = true
	w.evictionStarted = true
	connections := make([]ClientConn, 0, len(w.subscribers))
	for c := range w.subscribers {
		connections = append(connections, c)
	}
	w.subscribers = make(map[ClientConn]struct{})
	w.mu.Unlock()
	msg, _ := protocol.NewNotification(protocol.NotifyConversationEvicted, map[string]string{"conversation_id": w.conversationID})
	for _, c := range connections {
		_ = c.Send(msg)
	}
	w.stopCacheKeepalive()
	w.Stop()
}

func (w *ConversationWorker) reserveEviction() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	if w.closed || w.active || len(w.queue) > 0 || len(w.pendingSteers) > 0 {
		return false
	}
	w.closed = true
	return true
}

func (w *ConversationWorker) idleForRetention() bool {
	w.mu.Lock()
	defer w.mu.Unlock()
	return !w.closed && !w.active && len(w.queue) == 0 && len(w.pendingSteers) == 0
}

// Stop requests shutdown and waits for worker cleanup to finish.
func (w *ConversationWorker) Stop() {
	w.StopAsync()
	<-w.done
}

// StopAsync requests shutdown without waiting for an in-flight provider or tool
// to return. The run goroutine owns cleanup once it exits.
func (w *ConversationWorker) StopAsync() {
	w.mu.Lock()
	w.closed = true
	started := w.runStarted
	w.mu.Unlock()
	w.cancel()
	if started {
		return
	}
	w.cleanupOnce.Do(func() {
		w.outputStore.clear()
		if w.cleanup != nil {
			w.cleanup()
		}
	})
	w.doneOnce.Do(func() { close(w.done) })
}

func generateWorkerID(prefix string) string {
	b := make([]byte, 12)
	if _, err := rand.Read(b); err != nil {
		return fmt.Sprintf("%s-%d", prefix, time.Now().UnixNano())
	}
	return prefix + "_" + hex.EncodeToString(b)
}

func (w *ConversationWorker) executionPolicy() policy.Policy {
	w.mu.Lock()
	defer w.mu.Unlock()
	return w.engine.ExecutionPolicy()
}

func toolPermissionTarget(tool string, args map[string]any) string {
	if args == nil {
		return ""
	}
	switch tool {
	case "bash":
		cmd, _ := args["command"].(string)
		return cmd
	case "web_fetch":
		u, _ := args["url"].(string)
		return u
	default:
		for _, key := range []string{"path", "file_path", "directory", "pattern", "query"} {
			if v, ok := args[key].(string); ok && v != "" {
				return v
			}
		}
		return ""
	}
}

func (w *ConversationWorker) capturePreTurnCheckpoint(ctx context.Context, turnID, prompt string) {
	w.mu.Lock()
	mgr := w.checkpointMgr
	ws := w.workspaceDir
	engine := w.engine
	w.mu.Unlock()

	if mgr == nil || strings.TrimSpace(ws) == "" {
		return
	}
	cpCtx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	treeHash, err := mgr.Capture(cpCtx, ws)
	if err != nil {
		return
	}
	step := 0
	if engine != nil {
		step = engine.ContextBreakdown().TurnCount
	}
	preview := boundedActivityText(strings.TrimSpace(prompt), 120)
	_ = mgr.SaveCheckpoint(checkpoint.Checkpoint{
		ConversationID: w.conversationID,
		TurnID:         turnID,
		Step:           step,
		PromptPreview:  preview,
		TreeHash:       treeHash,
		CreatedAt:      time.Now().UTC(),
	})
}

// Compact triggers immediate history compaction on the active conversation engine.
func (w *ConversationWorker) Compact(ctx context.Context, instructions ...string) (*protocol.ConversationCompactResult, error) {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return nil, errors.New("conversation worker is closed")
	}
	if w.active {
		w.mu.Unlock()
		return nil, errors.New("cannot compact while a turn is running")
	}
	engine := w.engine
	w.mu.Unlock()
	if engine == nil {
		return nil, errors.New("conversation engine is unavailable")
	}
	instr := ""
	if len(instructions) > 0 {
		instr = instructions[0]
	}
	before, after, err := engine.ForceCompactWithInstructions(ctx, instr)
	if err != nil {
		return nil, err
	}
	return &protocol.ConversationCompactResult{
		ConversationID: w.conversationID,
		BeforeTokens:   before,
		AfterTokens:    after,
	}, nil
}

// AttachImages queues multimodal image attachments on the conversation engine for the next prompt.
func (w *ConversationWorker) AttachImages(images []provider.ImagePart) error {
	if len(images) == 0 {
		return nil
	}
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return errors.New("conversation worker is closed")
	}
	engine := w.engine
	w.mu.Unlock()
	if engine == nil {
		return errors.New("conversation engine is unavailable")
	}
	engine.AttachImages(images)
	return nil
}

// ContextBreakdown returns live token usage metrics and active config from the conversation engine.
func (w *ConversationWorker) ContextBreakdown() (*protocol.ConversationContextResult, error) {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return nil, errors.New("conversation worker is closed")
	}
	engine := w.engine
	w.mu.Unlock()
	if engine == nil {
		return nil, errors.New("conversation engine is unavailable")
	}
	bd := engine.ContextBreakdown()
	usage := engine.SessionUsage()
	model := engine.ModelName()
	costBD, _ := cost.EstimateCost(model, cost.TokenUsage{
		InputTokens:      int64(usage.PromptTokens),
		OutputTokens:     int64(usage.CompletionTokens),
		CacheReadTokens:  int64(usage.CacheReadTokens),
		CacheWriteTokens: int64(usage.CacheWriteTokens),
		ReasoningTokens:  int64(usage.ReasoningTokens),
	})
	return &protocol.ConversationContextResult{
		ConversationID:    w.conversationID,
		SystemTokens:      bd.SystemTokens,
		EpisodicTokens:    bd.EpisodicTokens,
		WorkingTailTokens: bd.WorkingTailTokens,
		TotalTokens:       bd.TotalTokens,
		MaxContextTokens:  bd.MaxContextTokens,
		UsagePercent:      bd.UsagePercent,
		BlockCount:        bd.BlockCount,
		TurnCount:         bd.TurnCount,
		CompactedStep:     bd.CompactedStep,
		HasActiveSession:  bd.HasActiveSession,
		PlanMode:          engine.PlanMode(),
		AcceptEdits:       engine.AcceptEdits(),
		Model:             model,
		InputTokens:       int64(usage.PromptTokens),
		OutputTokens:      int64(usage.CompletionTokens),
		CacheReadTokens:   int64(usage.CacheReadTokens),
		CacheWriteTokens:  int64(usage.CacheWriteTokens),
		ReasoningTokens:   int64(usage.ReasoningTokens),
		EstimatedCostUSD:  costBD.TotalUSD,
		CacheHitRate:      costBD.CacheHitRate,
		ReasoningEffort:   engine.ReasoningEffort(),
	}, nil
}

// SetConfig hot-swaps plan mode, accept-edits, model name, and/or reasoning effort on the active conversation engine.
func (w *ConversationWorker) SetConfig(params protocol.ConversationSetConfigParams) (*protocol.ConversationSetConfigResult, error) {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return nil, errors.New("conversation worker is closed")
	}
	if params.Model != nil && strings.TrimSpace(*params.Model) != "" && w.active {
		w.mu.Unlock()
		return nil, errors.New("cannot change model while a turn is running")
	}
	engine := w.engine
	store := w.store
	w.mu.Unlock()
	if engine == nil {
		return nil, errors.New("conversation engine is unavailable")
	}
	if params.PlanMode != nil {
		engine.SetPlanMode(*params.PlanMode)
	}
	if params.AcceptEdits != nil {
		engine.SetAcceptEdits(*params.AcceptEdits)
	}
	if params.Model != nil {
		if model := strings.TrimSpace(*params.Model); model != "" {
			var newProv provider.ModelProvider
			swappedProvider := false
			currentAPI := strings.ToLower(strings.TrimSpace(engine.ProviderAPIType()))
			targetAPI, apiKey, baseURL := resolveProviderForModel(model)
			if targetAPI != "" && !isSameProviderFamily(currentAPI, targetAPI) {
				if apiKey == "" {
					return nil, fmt.Errorf("missing API key for provider %q to switch to model %q", targetAPI, model)
				}
				p, err := provider.NewProvider(provider.FactoryConfig{
					APIType: targetAPI,
					BaseURL: baseURL,
					APIKey:  apiKey,
				})
				if err != nil {
					return nil, fmt.Errorf("create provider %q for model %q: %w", targetAPI, model, err)
				}
				newProv = p
				swappedProvider = true
			}
			if swappedProvider {
				engine.SetModelProviderWithConfig(newProv, model, targetAPI, baseURL)
			} else {
				engine.SetModelProvider(newProv, model)
			}
			if store != nil {
				ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
				defer cancel()
				if err := store.UpdateConversationModel(ctx, w.conversationID, model); err != nil {
					return nil, fmt.Errorf("persist updated conversation model: %w", err)
				}
				profile, err := store.GetConversationProviderProfile(ctx, w.conversationID)
				if err != nil {
					return nil, fmt.Errorf("load conversation provider profile: %w", err)
				}
				if profile == nil {
					profile = &persistence.ConversationProviderProfile{
						Policy:           engine.ExecutionPolicy(),
						BaseURL:          engine.ProviderBaseURL(),
						APIType:          engine.ProviderAPIType(),
						Model:            model,
						ReasoningEffort:  engine.ReasoningEffort(),
						MaxSteps:         engine.MaxSteps(),
						MaxContextTokens: engine.MaxContextTokens(),
						MaxOutputChars:   engine.MaxOutputChars(),
						WorkingTailSize:  engine.WorkingTailSize(),
						CredentialSource: persistence.ConversationCredentialDaemonDefault,
					}
				} else {
					profile.Model = model
					if swappedProvider {
						profile.APIType = engine.ProviderAPIType()
						profile.BaseURL = engine.ProviderBaseURL()
						profile.CredentialSource = persistence.ConversationCredentialDaemonDefault
					}
				}
				if err := store.SaveConversationProviderProfile(ctx, w.conversationID, profile); err != nil {
					return nil, fmt.Errorf("persist updated conversation provider profile: %w", err)
				}
			}
		}
	}
	if params.ReasoningEffort != nil {
		if err := engine.SetReasoningEffort(*params.ReasoningEffort); err != nil {
			return nil, err
		}
	}
	return &protocol.ConversationSetConfigResult{
		ConversationID:  w.conversationID,
		PlanMode:        engine.PlanMode(),
		AcceptEdits:     engine.AcceptEdits(),
		Model:           engine.ModelName(),
		ReasoningEffort: engine.ReasoningEffort(),
	}, nil
}

func isSameProviderFamily(currentAPI, targetAPI string) bool {
	if currentAPI == targetAPI {
		return true
	}
	if targetAPI == "auto" {
		switch currentAPI {
		case "", "auto", "openai", "chat", "responses":
			return true
		}
	}
	return false
}

func resolveProviderForModel(model string) (apiType, apiKey, baseURL string) {
	m := strings.ToLower(strings.TrimSpace(model))
	switch {
	case strings.HasPrefix(m, "claude"):
		key := strings.TrimSpace(os.Getenv("ANTHROPIC_API_KEY"))
		return "anthropic", key, "https://api.anthropic.com"
	case strings.HasPrefix(m, "gemini"):
		key := strings.TrimSpace(os.Getenv("GEMINI_API_KEY"))
		if key == "" {
			key = strings.TrimSpace(os.Getenv("GOOGLE_API_KEY"))
		}
		return "gemini", key, "https://generativelanguage.googleapis.com"
	case strings.HasPrefix(m, "gpt") || strings.HasPrefix(m, "o1") || strings.HasPrefix(m, "o3") || strings.HasPrefix(m, "o4"):
		key := strings.TrimSpace(os.Getenv("OPENAI_API_KEY"))
		return "auto", key, ""
	default:
		return "", "", ""
	}
}

func (w *ConversationWorker) attachAskUserTool(engine *agent.Engine) {
	if engine == nil || engine.Registry() == nil {
		return
	}
	if existing, ok := engine.Registry().Get("ask_user_question"); ok {
		if ask, ok := existing.(*tools.AskUserQuestionTool); ok {
			ask.SetHandler(w.handleAskUser)
			return
		}
	}
	engine.Registry().Register(tools.NewAskUserQuestionTool(w.handleAskUser))
}

func (w *ConversationWorker) handleAskUser(ctx context.Context, req tools.AskUserRequest) (string, error) {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return "", errors.New("conversation worker is closed")
	}
	controller := w.controller
	turnID := w.currentTurn
	timeout := w.approvalTimeout
	if timeout <= 0 {
		timeout = 15 * time.Minute
	}
	detachWait := w.askUserDetachWait
	if detachWait <= 0 {
		detachWait = 30 * time.Second
	}
	notif := protocol.AskUserRequestNotification{
		RequestID:      generateWorkerID("ask"),
		ConversationID: w.conversationID,
		TurnID:         turnID,
		Question:       req.Question,
		Options:        append([]string(nil), req.Options...),
		MultiSelect:    req.MultiSelect,
	}
	pending := &pendingAskUserRequest{
		request:  notif,
		result:   make(chan protocol.AskUserRespondParams, 1),
		attached: make(chan struct{}, 1),
	}
	w.pendingAskUser = pending
	w.mu.Unlock()

	defer func() {
		w.mu.Lock()
		if w.pendingAskUser == pending {
			w.pendingAskUser = nil
		}
		w.mu.Unlock()
	}()

	if controller == nil {
		waitTimer := time.NewTimer(detachWait)
		defer waitTimer.Stop()
		select {
		case <-pending.attached:
			w.mu.Lock()
			controller = w.controller
			w.mu.Unlock()
		case <-ctx.Done():
			return "", ctx.Err()
		case <-w.ctx.Done():
			return "", w.ctx.Err()
		case <-waitTimer.C:
			return "", errors.New("no interactive controller attached to answer ask_user_question")
		}
		if controller == nil {
			return "", errors.New("no interactive controller attached to answer ask_user_question")
		}
	}
	if err := sendAskUserRequest(controller, notif); err != nil {
		return "", fmt.Errorf("send ask_user_question request: %w", err)
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case resp := <-pending.result:
		if resp.Canceled {
			return "", errors.New("user canceled the question")
		}
		if len(resp.SelectedOptions) > 0 && strings.TrimSpace(resp.Answer) == "" {
			return strings.Join(resp.SelectedOptions, ", "), nil
		}
		return strings.TrimSpace(resp.Answer), nil
	case <-ctx.Done():
		return "", ctx.Err()
	case <-w.ctx.Done():
		return "", w.ctx.Err()
	case <-timer.C:
		return "", errors.New("timed out waiting for user response")
	}
}

// RespondAskUser fulfills a pending ask_user_question prompt owned by conn.
func (w *ConversationWorker) RespondAskUser(conn ClientConn, params protocol.AskUserRespondParams) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if conn == nil || w.controller != conn {
		return errors.New("only the conversation controller may respond to ask_user requests")
	}
	pending := w.pendingAskUser
	if pending == nil || pending.responded {
		return errors.New("no pending ask_user request")
	}
	if params.RequestID != "" && pending.request.RequestID != params.RequestID {
		return errors.New("ask_user request ID does not match active prompt")
	}
	pending.responded = true
	select {
	case pending.result <- params:
		return nil
	default:
		pending.responded = false
		return errors.New("ask_user response channel busy")
	}
}

func (w *ConversationWorker) pendingAskUserForController(conn ClientConn) []protocol.AskUserRequestNotification {
	w.mu.Lock()
	defer w.mu.Unlock()
	if conn == nil || w.controller != conn || w.pendingAskUser == nil || w.pendingAskUser.responded {
		return nil
	}
	return []protocol.AskUserRequestNotification{w.pendingAskUser.request}
}

func sendAskUserRequest(conn ClientConn, req protocol.AskUserRequestNotification) error {
	msg, err := protocol.NewNotification(protocol.NotifyAskUserRequested, req)
	if err != nil {
		return err
	}
	return conn.SendWithTimeout(msg, time.Second)
}

// Rename persists a new display title for this conversation.
func (w *ConversationWorker) Rename(ctx context.Context, title string) (*protocol.ConversationRenameResult, error) {
	trimmed := strings.TrimSpace(title)
	if trimmed == "" {
		return nil, errors.New("title cannot be empty")
	}
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return nil, errors.New("conversation worker is closed")
	}
	store := w.store
	w.mu.Unlock()
	if err := store.UpdateConversationTitle(ctx, w.conversationID, trimmed); err != nil {
		return nil, err
	}
	return &protocol.ConversationRenameResult{
		ConversationID: w.conversationID,
		Title:          trimmed,
	}, nil
}

// SideQuestion answers an ephemeral question (/btw) without mutating history.
func (w *ConversationWorker) SideQuestion(ctx context.Context, question string) (*protocol.ConversationSideQuestionResult, error) {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return nil, errors.New("conversation worker is closed")
	}
	engine := w.engine
	w.mu.Unlock()
	if engine == nil {
		return nil, errors.New("conversation engine is unavailable")
	}
	answer, err := engine.SideQuestion(ctx, question)
	if err != nil {
		return nil, err
	}
	return &protocol.ConversationSideQuestionResult{
		ConversationID: w.conversationID,
		Answer:         answer,
	}, nil
}

func (w *ConversationWorker) bgShellManager() *tools.BackgroundShellManager {
	w.mu.Lock()
	engine := w.engine
	w.mu.Unlock()
	if engine == nil || engine.Registry() == nil {
		return nil
	}
	t, ok := engine.Registry().Get("bash_output")
	if !ok {
		return nil
	}
	bo, ok := t.(*tools.BashOutputTool)
	if !ok {
		return nil
	}
	return bo.Manager()
}

func bgShellInfoFromStatus(st tools.BackgroundShellStatus) protocol.BGShellInfo {
	return protocol.BGShellInfo{
		ID:         st.ID,
		Command:    st.Command,
		Status:     st.Status,
		ExitCode:   st.ExitCode,
		DurationMS: st.Duration.Milliseconds(),
		Stdout:     st.Stdout,
		Stderr:     st.Stderr,
	}
}

// ListBGShells returns active and completed background shell jobs for this conversation.
func (w *ConversationWorker) ListBGShells() (*protocol.BGShellListResult, error) {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return nil, errors.New("conversation worker is closed")
	}
	w.mu.Unlock()
	mgr := w.bgShellManager()
	if mgr == nil {
		return &protocol.BGShellListResult{
			ConversationID: w.conversationID,
			Jobs:           []protocol.BGShellInfo{},
		}, nil
	}
	statuses := mgr.List()
	jobs := make([]protocol.BGShellInfo, 0, len(statuses))
	for _, st := range statuses {
		jobs = append(jobs, bgShellInfoFromStatus(st))
	}
	return &protocol.BGShellListResult{
		ConversationID: w.conversationID,
		Jobs:           jobs,
	}, nil
}

// KillBGShell terminates a background shell job owned by this conversation.
func (w *ConversationWorker) KillBGShell(jobID string) (*protocol.BGShellKillResult, error) {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return nil, errors.New("conversation worker is closed")
	}
	w.mu.Unlock()
	id := strings.TrimSpace(jobID)
	if id == "" {
		return nil, errors.New("job_id is required")
	}
	mgr := w.bgShellManager()
	if mgr == nil {
		return nil, errors.New("background shell manager is unavailable")
	}
	st, err := mgr.Kill(id)
	if err != nil {
		return nil, err
	}
	return &protocol.BGShellKillResult{
		ConversationID: w.conversationID,
		Job:            bgShellInfoFromStatus(st),
	}, nil
}

// InjectNote appends a bounded context note into the active conversation history.
func (w *ConversationWorker) InjectNote(ctx context.Context, note string) (*protocol.ConversationInjectNoteResult, error) {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return nil, errors.New("conversation worker is closed")
	}
	engine := w.engine
	w.mu.Unlock()
	if engine == nil {
		return nil, errors.New("conversation engine is unavailable")
	}
	if err := engine.InjectContextNote(ctx, note); err != nil {
		return nil, err
	}
	return &protocol.ConversationInjectNoteResult{
		ConversationID: w.conversationID,
		Accepted:       true,
	}, nil
}

// Checkpoints lists captured shadow-git checkpoints for this conversation.
func (w *ConversationWorker) Checkpoints() (*protocol.ConversationCheckpointsResult, error) {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return nil, errors.New("conversation worker is closed")
	}
	mgr := w.checkpointMgr
	ws := w.workspaceDir
	w.mu.Unlock()
	if mgr == nil {
		return &protocol.ConversationCheckpointsResult{
			ConversationID: w.conversationID,
			Checkpoints:    []protocol.ConversationCheckpoint{},
		}, nil
	}
	list, err := mgr.ListCheckpoints(w.conversationID)
	if err != nil {
		return nil, err
	}
	var currentTree string
	if strings.TrimSpace(ws) != "" {
		diffCtx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		if tree, capErr := mgr.Capture(diffCtx, ws); capErr == nil {
			currentTree = tree
		}
		cancel()
	}
	out := make([]protocol.ConversationCheckpoint, 0, len(list))
	for _, cp := range list {
		item := protocol.ConversationCheckpoint{
			ID:            cp.ID,
			TurnID:        cp.TurnID,
			Step:          cp.Step,
			PromptPreview: cp.PromptPreview,
			TreeHash:      cp.TreeHash,
			CreatedAt:     cp.CreatedAt.UTC().Format(time.RFC3339),
		}
		if currentTree != "" && cp.TreeHash != "" && cp.TreeHash != currentTree {
			diffCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
			if changes, diffErr := mgr.DiffFiles(diffCtx, ws, cp.TreeHash, currentTree); diffErr == nil && len(changes) > 0 {
				item.FilesChanged = len(changes)
				paths := make([]string, 0, len(changes))
				for _, ch := range changes {
					paths = append(paths, ch.Path)
				}
				item.ChangedFiles = paths
			}
			cancel()
		}
		out = append(out, item)
	}
	return &protocol.ConversationCheckpointsResult{
		ConversationID: w.conversationID,
		Checkpoints:    out,
	}, nil
}

// Rewind restores workspace files and/or conversation context to a captured checkpoint.
func (w *ConversationWorker) Rewind(ctx context.Context, params protocol.ConversationRewindParams) (*protocol.ConversationRewindResult, error) {
	w.mu.Lock()
	if w.closed {
		w.mu.Unlock()
		return nil, errors.New("conversation worker is closed")
	}
	if w.active {
		w.mu.Unlock()
		return nil, errors.New("cannot rewind while a turn is running")
	}
	mgr := w.checkpointMgr
	ws := w.workspaceDir
	engine := w.engine
	w.mu.Unlock()

	if mgr == nil {
		return nil, errors.New("checkpoint manager is unavailable")
	}
	mode := strings.TrimSpace(params.Mode)
	if mode == "" {
		mode = protocol.RewindModeCodeAndConversation
	}
	switch mode {
	case protocol.RewindModeCodeOnly, protocol.RewindModeConversationOnly, protocol.RewindModeCodeAndConversation:
	default:
		return nil, fmt.Errorf("invalid rewind mode %q", mode)
	}
	cp, ok, err := mgr.GetCheckpoint(w.conversationID, params.CheckpointID)
	if err != nil {
		return nil, err
	}
	if !ok {
		return nil, fmt.Errorf("checkpoint %q not found", params.CheckpointID)
	}

	var restored []protocol.RewindFileChange
	if mode == protocol.RewindModeCodeOnly || mode == protocol.RewindModeCodeAndConversation {
		if strings.TrimSpace(ws) == "" {
			return nil, errors.New("workspace directory is unavailable for code rewind")
		}
		changes, err := mgr.Restore(ctx, ws, cp.TreeHash, "")
		if err != nil {
			return nil, err
		}
		restored = make([]protocol.RewindFileChange, 0, len(changes))
		for _, ch := range changes {
			restored = append(restored, protocol.RewindFileChange{
				Path:   ch.Path,
				Status: string(ch.Status),
			})
		}
	}

	if mode == protocol.RewindModeConversationOnly || mode == protocol.RewindModeCodeAndConversation {
		if err := w.store.TruncateConversationToStep(ctx, w.conversationID, cp.Step); err != nil {
			return nil, fmt.Errorf("truncate conversation history to step %d: %w", cp.Step, err)
		}
		if engine != nil {
			newRuntime, err := agent.RestoreConversationRuntime(ctx, engine, w.store, w.conversationID)
			if err != nil {
				return nil, fmt.Errorf("reload conversation history after rewind: %w", err)
			}
			newRuntime.SetApplySubmissionHook(w.applySubmission)
			newRuntime.SetTurnOutcomeHook(w.finishTurn)
			w.mu.Lock()
			w.runtime = newRuntime
			w.mu.Unlock()
		}
	}

	msg := fmt.Sprintf("Rewound to checkpoint %s (%s): %d file(s) restored.", cp.ID, mode, len(restored))
	return &protocol.ConversationRewindResult{
		ConversationID: w.conversationID,
		CheckpointID:   cp.ID,
		Mode:           mode,
		RestoredFiles:  restored,
		Message:        msg,
	}, nil
}
