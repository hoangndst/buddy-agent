package daemon

import (
	"context"
	"encoding/json"
	"fmt"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/hoangndst/buddy-agent/internal/agent"
	"github.com/hoangndst/buddy-agent/internal/daemon/protocol"
)

// ClientConn abstracts an active client connection.
type ClientConn interface {
	ID() string
	Send(msg *protocol.JSONRPCMessage) error
	SendWithTimeout(msg *protocol.JSONRPCMessage, timeout time.Duration) error
	Close() error
}

// SessionWorker coordinates headless execution of an agent session, event broadcasting,
// in-memory replay buffers, and out-of-band control signaling.
type SessionWorker struct {
	mu          sync.RWMutex
	sessionID   string
	task        string
	engine      *agent.Engine
	ctx         context.Context
	cancelFunc  context.CancelFunc
	ringBuffer  *EventRingBuffer
	controller  ClientConn
	subscribers map[ClientConn]struct{}
	active      bool
	err         error
	result      string
	pending     *sessionApproval
	cleanup     func()
	onComplete  func()
	done        chan struct{}
	doneOnce    sync.Once
}

// NewSessionWorker constructs a new SessionWorker bound to a ReAct engine.
func NewSessionWorker(
	parentCtx context.Context,
	sessionID string,
	task string,
	engine *agent.Engine,
	controller ClientConn,
	cleanup func(),
) *SessionWorker {
	ctx, cancel := context.WithCancel(parentCtx)
	w := &SessionWorker{
		sessionID:   sessionID,
		task:        task,
		engine:      engine,
		ctx:         ctx,
		cancelFunc:  cancel,
		ringBuffer:  NewEventRingBuffer(DefaultRingBufferCapacity),
		controller:  controller,
		subscribers: make(map[ClientConn]struct{}),

		cleanup:     cleanup,
		done:        make(chan struct{}),
	}
	if controller != nil {
		w.subscribers[controller] = struct{}{}
	}
	if engine != nil {
		engine.SetToolInterceptor(w.interceptTool)
	}
	return w
}

// SessionID returns the identifier of the session.
func (w *SessionWorker) SessionID() string {
	return w.sessionID
}

// IsActive returns whether the session is currently executing.
func (w *SessionWorker) IsActive() bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.active
}

// SetOnComplete configures a completion hook invoked after worker execution finishes.
func (w *SessionWorker) SetOnComplete(fn func()) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.onComplete = fn
}

// Result returns the execution output and error once completed.
func (w *SessionWorker) Result() (string, error) {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.result, w.err
}

// Done returns a channel that is closed when the session worker finishes execution.
func (w *SessionWorker) Done() <-chan struct{} {
	return w.done
}

// Start launches the headless ReAct loop in a dedicated goroutine.
func (w *SessionWorker) Start() {
	w.mu.Lock()
	w.active = true
	w.mu.Unlock()

	go func() {
		defer func() {
			if w.cleanup != nil {
				w.cleanup()
			}
			w.mu.Lock()
			w.engine = nil
			w.mu.Unlock()
			if w.onComplete != nil {
				w.onComplete()
			}
			w.doneOnce.Do(func() { close(w.done) })
		}()

		res, err := w.engine.Run(w.ctx, w.task)

		w.mu.Lock()
		w.active = false
		w.result = res
		w.err = err
		w.mu.Unlock()

		// Emit final event
		finalType := agent.EventFinished
		finalContent := res
		if err != nil {
			finalType = agent.EventError
			finalContent = err.Error()
		}
		w.EmitTerminalEvent(agent.Event{
			Type:      finalType,
			Content:   finalContent,
			Timestamp: time.Now(),
		})
	}()
}

// maxNotificationFieldBytes limits unescaped event fields before the final encoded frame-size check.
const maxNotificationFieldBytes = 256 * 1024

func truncateForEvent(s string, maxBytes int) string {
	if len(s) <= maxBytes {
		return s
	}
	const suffix = "\n... [output truncated for streaming]"
	if maxBytes <= len(suffix) {
		return s[:utf8SafePrefix(s, maxBytes)]
	}
	return s[:utf8SafePrefix(s, maxBytes-len(suffix))] + suffix
}

func utf8SafePrefix(s string, maxBytes int) int {
	if maxBytes > len(s) {
		maxBytes = len(s)
	}
	for maxBytes > 0 && maxBytes < len(s) && !utf8.RuneStart(s[maxBytes]) {
		maxBytes--
	}
	return maxBytes
}

func createEventNotification(sessionID string, eventID uint64, evt agent.Event, terminal bool) (*protocol.JSONRPCMessage, error) {
	sessionID = truncateForEvent(sessionID, maxNotificationFieldBytes)
	eventType := truncateForEvent(string(evt.Type), maxNotificationFieldBytes)
	toolName := truncateForEvent(evt.ToolName, maxNotificationFieldBytes)
	toolCallID := truncateForEvent(evt.ToolCallID, maxNotificationFieldBytes)
	content := evt.Content
	if content == "" && evt.Type == agent.EventToolArgDelta && evt.ToolArgs != "" {
		content = evt.ToolArgs
	}
	if content == "" && evt.ToolResult != "" {
		if len(evt.ToolResult) > 1024 {
			content = evt.ToolResult[:utf8SafePrefix(evt.ToolResult, 1024)] + "..."
		} else {
			content = evt.ToolResult
		}
	}
	if content == "" && evt.Error != nil {
		content = evt.Error.Error()
	}
	if len(content) > maxNotificationFieldBytes {
		content = truncateForEvent(content, maxNotificationFieldBytes)
	}

	toolResult := evt.ToolResult
	if len(toolResult) > maxNotificationFieldBytes {
		toolResult = truncateForEvent(toolResult, maxNotificationFieldBytes)
	}

	errorText := ""
	if evt.Error != nil {
		errorText = truncateForEvent(evt.Error.Error(), maxNotificationFieldBytes)
	}

	for {
		data := map[string]any{
			"step":         evt.Step,
			"tool_name":    toolName,
			"tool_call_id": toolCallID,
			"exit_code":    evt.ToolExitCode,
			"duration_ms":  evt.Duration.Milliseconds(),
			"tool_result":  toolResult,
			"terminal":     terminal,
		}
		if evt.ActivityID.ToolCallID != "" {
			data["activity_id"] = evt.ActivityID
		}
		if evt.ParentActivityID.ToolCallID != "" {
			data["parent_activity_id"] = evt.ParentActivityID
			data["depth"] = evt.Depth
		}
		if evt.OutputRef != "" {
			data["output_ref"] = evt.OutputRef
			data["output_bytes"] = evt.OutputBytes
			data["output_truncated"] = evt.OutputTruncated
		}
		if evt.ToolArgs != "" {
			if summary := toolActivitySummary(evt.ToolName, evt.ToolArgs); summary != "" {
				data["activity_summary"] = summary
			}
			var argsMap map[string]any
			if err := json.Unmarshal([]byte(evt.ToolArgs), &argsMap); err == nil {
				if evt.ToolName == "invoke_subagent" {
					if role, ok := argsMap["role"].(string); ok && role != "" {
						data["agent_name"] = role
					}
				}
				if p, ok := argsMap["path"].(string); ok && p != "" {
					data["path"] = p
				} else if p, ok := argsMap["file_path"].(string); ok && p != "" {
					data["path"] = p
				}
				if l, ok := argsMap["line"].(float64); ok && l > 0 {
					data["line"] = l
				} else if l, ok := argsMap["line_number"].(float64); ok && l > 0 {
					data["line"] = l
				}
			}
		}
		if evt.Error != nil {
			data["error"] = errorText
		}

		msg, err := protocol.NewNotification(protocol.NotifySessionEvent, protocol.SessionEventNotification{
			SessionID: sessionID,
			EventID:   eventID,
			Type:      eventType,
			Content:   content,
			Data:      data,
		})
		if err != nil {
			return nil, err
		}
		encoded, err := protocol.EncodeMessage(msg)
		if err != nil {
			return nil, err
		}
		if len(encoded) <= protocol.DefaultMaxMessageSize {
			return msg, nil
		}

		fields := []*string{&sessionID, &eventType, &toolName, &toolCallID, &content, &toolResult, &errorText}
		largest := fields[0]
		for _, field := range fields[1:] {
			if len(*field) > len(*largest) {
				largest = field
			}
		}
		if len(*largest) == 0 {
			return nil, fmt.Errorf("event notification exceeds maximum frame size (%d bytes)", protocol.DefaultMaxMessageSize)
		}
		*largest = truncateForEvent(*largest, len(*largest)/2)
	}
}

func createConversationEventNotification(conversationID, workerEpoch string, sequence uint64, turnID string, evt agent.Event, terminal bool) (*protocol.JSONRPCMessage, error) {
	msg, err := createEventNotification(conversationID, sequence, evt, terminal)
	if err != nil {
		return nil, err
	}
	var event protocol.SessionEventNotification
	if err := json.Unmarshal(msg.Params, &event); err != nil {
		return nil, err
	}
	event.ConversationID = conversationID
	event.TurnID = turnID
	event.WorkerEpoch = workerEpoch
	event.Sequence = sequence
	event.HistoryRevision = evt.HistoryRevision
	return protocol.NewNotification(protocol.NotifyConversationEvent, event)
}

// EmitEvent appends an event to the ring buffer and broadcasts it to all subscribers.
func (w *SessionWorker) EmitEvent(evt agent.Event) {
	w.emitEvent(evt, false)
}

// EmitTerminalEvent appends a terminal completion or error event to the ring buffer and broadcasts it.
func (w *SessionWorker) EmitTerminalEvent(evt agent.Event) {
	w.emitEvent(evt, true)
}

func (w *SessionWorker) emitEvent(evt agent.Event, terminal bool) {
	eventID := w.ringBuffer.PushWithTerminal(evt, terminal)

	notify, err := createEventNotification(w.sessionID, eventID, evt, terminal)
	if err != nil {
		return
	}

	w.mu.RLock()
	subs := make([]ClientConn, 0, len(w.subscribers))
	for conn := range w.subscribers {
		subs = append(subs, conn)
	}
	w.mu.RUnlock()

	for _, conn := range subs {
		if sendErr := conn.Send(notify); sendErr != nil {
			w.Detach(conn)
			_ = conn.Close()
		}
	}
}

// Attach registers a client connection, replays missed events, and returns assigned role.
func (w *SessionWorker) Attach(conn ClientConn, lastEventID uint64, takeControl bool) (string, error) {
	w.mu.Lock()
	defer w.mu.Unlock()

	role := "observer"
	if takeControl || w.controller == nil {
		role = "controller"
	}

	// Replay buffered events before registering to live subscribers,
	// holding mutex so no new live events can overtake replay history
	missed := w.ringBuffer.ReplayAfter(lastEventID)
	for _, item := range missed {
		notify, err := createEventNotification(w.sessionID, item.EventID, item.Event, item.Terminal)
		if err != nil {
			continue
		}
		if err := conn.SendWithTimeout(notify, 1*time.Second); err != nil {
			_ = conn.Close()
			return role, err
		}
	}

	// A failed replay must not displace the current controller.
	if role == "controller" && w.controller != conn {
		w.clearApprovalLocked()
		w.controller = conn
	}
	// Register to live subscribers only AFTER all historical events have been enqueued
	w.subscribers[conn] = struct{}{}

	return role, nil
}

// Detach removes a client connection from active subscribers without stopping execution.
func (w *SessionWorker) Detach(conn ClientConn) {
	w.mu.Lock()
	defer w.mu.Unlock()

	delete(w.subscribers, conn)
	if w.controller == conn {
		w.clearApprovalLocked()
		w.controller = nil
	}
}

// Cancel immediately triggers context cancellation for the running engine.
func (w *SessionWorker) Cancel() {
	w.cancelFunc()
}

// IsController reports whether the given client is the current primary controller of the session.
func (w *SessionWorker) IsController(conn ClientConn) bool {
	w.mu.RLock()
	defer w.mu.RUnlock()
	return w.controller == conn
}

type sessionApproval struct {
	id     string
	result chan bool
}

func (w *SessionWorker) clearApprovalLocked() {
	if w.pending != nil {
		close(w.pending.result)
		w.pending = nil
	}
}

func (w *SessionWorker) interceptTool(ctx context.Context, tool string, raw json.RawMessage) (bool, json.RawMessage, error) {
	args, replacement, err := agent.ApprovalArguments(tool, raw)
	if err != nil {
		return false, nil, err
	}
	allowed, err := w.requestPermission(ctx, tool, args)
	return allowed, replacement, err
}

func (w *SessionWorker) requestPermission(ctx context.Context, tool string, args map[string]any) (bool, error) {
	if err := ctx.Err(); err != nil {
		return false, err
	}
	pending := &sessionApproval{id: generateWorkerID("permission"), result: make(chan bool, 1)}
	w.mu.Lock()
	ctrl := w.controller
	if ctrl == nil || w.pending != nil {
		w.mu.Unlock()
		return false, &agent.ToolDeniedError{Reason: "no available session controller"}
	}
	w.pending = pending
	w.mu.Unlock()
	defer func() {
		w.mu.Lock()
		defer w.mu.Unlock()
		if w.pending == pending {
			w.clearApprovalLocked()
		}
	}()
	notify, err := protocol.NewNotification(protocol.NotifyPermissionRequired, protocol.PermissionRequestNotification{
		RequestID: pending.id, SessionID: w.sessionID, Tool: tool, Arguments: args,
	})
	if err != nil {
		return false, err
	}
	if err := ctrl.SendWithTimeout(notify, time.Second); err != nil {
		return false, err
	}
	timer := time.NewTimer(15 * time.Minute)
	defer timer.Stop()
	select {
	case allowed, ok := <-pending.result:
		if !ok {
			return false, &agent.ToolDeniedError{Reason: "session controller disconnected or changed"}
		}
		if err := ctx.Err(); err != nil {
			return false, err
		}
		return allowed, nil
	case <-ctx.Done():
		return false, ctx.Err()
	case <-timer.C:
		return false, fmt.Errorf("tool approval timed out")
	}
}

// RespondPermission validates ownership and consumes a single pending decision atomically.
func (w *SessionWorker) RespondPermission(conn ClientConn, requestID string, allowed bool) error {
	w.mu.Lock()
	defer w.mu.Unlock()
	if conn == nil || conn != w.controller || w.pending == nil || w.pending.id != requestID {
		return fmt.Errorf("no matching permission request for controller")
	}
	w.pending.result <- allowed
	w.pending = nil
	return nil
}

// RequestPermission requests a single decision under the session lifetime.
func (w *SessionWorker) RequestPermission(tool string, args map[string]any) (bool, error) {
	return w.requestPermission(w.ctx, tool, args)
}
