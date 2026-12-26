package daemon

import (
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hoangndst/buddy-agent/internal/agent/provider"
	"github.com/hoangndst/buddy-agent/internal/cron"
	"github.com/hoangndst/buddy-agent/internal/daemon/protocol"
	"github.com/hoangndst/buddy-agent/internal/daemon/security"
	"github.com/hoangndst/buddy-agent/internal/lsp"
	"github.com/hoangndst/buddy-agent/internal/mcp"
	"github.com/hoangndst/buddy-agent/internal/persistence"
	"github.com/hoangndst/buddy-agent/internal/policy"
	"github.com/hoangndst/buddy-agent/internal/tools/subprocess"
)

const maxConcurrentCronJobs = 4

// Server coordinates the Unix Domain Socket listener, client connection pumps,
// JSON-RPC dispatch, and graceful shutdown draining.
type Server struct {
	socketMgr     *SocketManager
	sessionMgr    *SessionManager
	cronScheduler *cron.Scheduler
	cronMu        sync.RWMutex
	cronStatus    map[string]CronJobRunStatus
	cronSem       chan struct{}
	startTime     time.Time
	clientsMu     sync.RWMutex
	clients       map[string]*clientConnection
	shutdownCh    chan struct{}
	closed        atomic.Bool
	ctx           context.Context
	cancel        context.CancelFunc
}

// CronJobRunStatus records the latest execution result of a scheduled cron job.
type CronJobRunStatus struct {
	JobID      string
	SessionID  string
	Status     string // "running", "completed", "failed"
	StartedAt  time.Time
	FinishedAt time.Time
	Error      string
}

type clientConnection struct {
	id                  string
	conn                net.Conn
	codec               *protocol.StreamCodec
	outbound            chan *protocol.JSONRPCMessage
	outboundMu          sync.RWMutex
	server              *Server
	activeSess          map[string]*SessionWorker
	activeConversations map[string]*ConversationWorker
	sessMu              sync.Mutex
	closed              atomic.Bool
}

func (c *clientConnection) ID() string {
	return c.id
}

func (c *clientConnection) Send(msg *protocol.JSONRPCMessage) error {
	c.outboundMu.RLock()
	defer c.outboundMu.RUnlock()

	if c.closed.Load() {
		return fmt.Errorf("connection closed")
	}
	select {
	case c.outbound <- msg:
		return nil
	default:
		return fmt.Errorf("client outbound buffer full; dropping frame")
	}
}

func (c *clientConnection) SendWithTimeout(msg *protocol.JSONRPCMessage, timeout time.Duration) error {
	c.outboundMu.RLock()
	defer c.outboundMu.RUnlock()

	if c.closed.Load() {
		return fmt.Errorf("connection closed")
	}

	timer := time.NewTimer(timeout)
	defer timer.Stop()

	select {
	case c.outbound <- msg:
		return nil
	case <-timer.C:
		return fmt.Errorf("client outbound buffer timed out after %v", timeout)
	}
}

func (c *clientConnection) Close() error {
	if c.closed.CompareAndSwap(false, true) {
		c.outboundMu.Lock()
		close(c.outbound)
		c.outboundMu.Unlock()
		return c.conn.Close()
	}
	return nil
}

// NewServer creates a new Server instance.
func NewServer(sockMgr *SocketManager, sessionMgr *SessionManager) *Server {
	ctx, cancel := context.WithCancel(context.Background())
	return &Server{
		socketMgr:  sockMgr,
		sessionMgr: sessionMgr,
		cronStatus: make(map[string]CronJobRunStatus),
		cronSem:    make(chan struct{}, maxConcurrentCronJobs),
		startTime:  time.Now(),
		clients:    make(map[string]*clientConnection),
		shutdownCh: make(chan struct{}),
		ctx:        ctx,
		cancel:     cancel,
	}
}

// SetCronScheduler attaches a cron.Scheduler executed every 30 seconds by the daemon.
func (s *Server) SetCronScheduler(sched *cron.Scheduler) {
	s.cronMu.Lock()
	s.cronScheduler = sched
	s.cronMu.Unlock()
}

// CronScheduler returns the daemon's configured cron.Scheduler, if any.
func (s *Server) CronScheduler() *cron.Scheduler {
	s.cronMu.RLock()
	defer s.cronMu.RUnlock()
	return s.cronScheduler
}

// CronLastStatus returns the most recent run status recorded for a cron job.
func (s *Server) CronLastStatus(jobID string) (CronJobRunStatus, bool) {
	s.cronMu.RLock()
	defer s.cronMu.RUnlock()
	st, ok := s.cronStatus[jobID]
	return st, ok
}

// Start acquires the socket lock, binds the listener, and starts the accept loop.
func (s *Server) Start() error {
	listener, err := s.socketMgr.AcquireLockAndBind()
	if err != nil {
		return err
	}

	go s.acceptLoop(listener)
	go s.cronLoop()
	return nil
}

func (s *Server) cronLoop() {
	ticker := time.NewTicker(30 * time.Second)
	defer ticker.Stop()
	for {
		select {
		case <-s.ctx.Done():
			return
		case now := <-ticker.C:
			s.runDueCronJobs(now)
		}
	}
}

func (s *Server) runDueCronJobs(now time.Time) {
	s.cronMu.RLock()
	sched := s.cronScheduler
	s.cronMu.RUnlock()
	if sched == nil {
		return
	}
	for _, job := range sched.Due(now) {
		j := job
		go func() {
			if s.cronSem != nil {
				select {
				case s.cronSem <- struct{}{}:
					defer func() { <-s.cronSem }()
				case <-s.ctx.Done():
					return
				}
			}
			params := protocol.SessionStartParams{
				Policy:       policy.Policy{Sandbox: "workspace-write", Approval: "never", Network: "disabled"},
				Task:         j.Prompt,
				WorkspaceDir: j.WorkDir,
			}
			worker, err := s.sessionMgr.StartSession(s.ctx, params, nil)
			status := CronJobRunStatus{JobID: j.ID, StartedAt: now}
			if err != nil {
				status.Status = "failed"
				status.FinishedAt = time.Now()
				status.Error = err.Error()
				s.cronMu.Lock()
				s.cronStatus[j.ID] = status
				s.cronMu.Unlock()
				return
			}
			if worker != nil {
				status.SessionID = worker.SessionID()
				status.Status = "running"
				s.cronMu.Lock()
				s.cronStatus[j.ID] = status
				s.cronMu.Unlock()

				select {
				case <-worker.Done():
				case <-s.ctx.Done():
				}
				_, runErr := worker.Result()
				status.FinishedAt = time.Now()
				if runErr != nil {
					status.Status = "failed"
					status.Error = runErr.Error()
				} else {
					status.Status = "completed"
				}
				s.cronMu.Lock()
				s.cronStatus[j.ID] = status
				s.cronMu.Unlock()
			}
		}()
	}
}

func (s *Server) acceptLoop(listener net.Listener) {
	for {
		conn, err := listener.Accept()
		if err != nil {
			if s.closed.Load() {
				return
			}
			continue
		}

		// Verify peer credentials at kernel socket boundary
		if credErr := security.VerifyPeerCredentials(conn); credErr != nil {
			_ = conn.Close()
			continue
		}

		go s.handleConnection(conn)
	}
}

func generateClientID() string {
	b := make([]byte, 4)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func (s *Server) handleConnection(conn net.Conn) {
	client := &clientConnection{
		id:                  generateClientID(),
		conn:                conn,
		codec:               protocol.NewStreamCodec(conn, conn),
		outbound:            make(chan *protocol.JSONRPCMessage, 1024),
		server:              s,
		activeSess:          make(map[string]*SessionWorker),
		activeConversations: make(map[string]*ConversationWorker),
	}

	s.clientsMu.Lock()
	s.clients[client.id] = client
	s.clientsMu.Unlock()

	defer func() {
		s.clientsMu.Lock()
		delete(s.clients, client.id)
		s.clientsMu.Unlock()

		// Detach from all active sessions
		client.sessMu.Lock()
		for _, worker := range client.activeSess {
			worker.Detach(client)
		}
		for _, worker := range client.activeConversations {
			worker.Detach(client)
		}
		client.sessMu.Unlock()

		_ = client.Close()
	}()

	// Dedicated outbound writer goroutine
	go func() {
		for msg := range client.outbound {
			if writeErr := client.codec.WriteMessage(msg); writeErr != nil {
				_ = client.Close()
				return
			}
		}
	}()

	// Inbound message pump
	for {
		msg, err := client.codec.ReadMessage()
		if err != nil {
			if errors.Is(err, io.EOF) {
				return
			}
			var streamErr *protocol.StreamReadError
			if errors.As(err, &streamErr) {
				return
			}
			// Malformed JSON on an otherwise intact scanned line: skip and continue
			continue
		}

		s.dispatchMessage(client, msg)
	}
}

func (s *Server) dispatchMessage(client *clientConnection, msg *protocol.JSONRPCMessage) {
	switch msg.Method {
	case protocol.MethodDaemonPing:
		if msg.ID != nil {
			res, _ := protocol.NewResponse(*msg.ID, map[string]string{"status": "pong"})
			_ = client.Send(res)
		}

	case protocol.MethodDaemonStatus:
		if msg.ID != nil {
			active := s.sessionMgr.ListActiveSessions()
			uptime := int64(time.Since(s.startTime).Seconds())
			statusRes := protocol.DaemonStatusResult{
				PID:            os.Getpid(),
				UptimeSeconds:  uptime,
				SocketPath:     s.socketMgr.SocketPath(),
				ActiveSessions: active,
			}
			res, _ := protocol.NewResponse(*msg.ID, statusRes)
			_ = client.Send(res)
		}

	case protocol.MethodDaemonCapabilities:
		if msg.ID != nil {
			res, _ := protocol.NewResponse(*msg.ID, protocol.DaemonCapabilitiesResult{ProtocolVersion: 1, ExecutionPolicy: true, RestrictedShell: subprocess.SandboxInstalled(), Methods: []string{
				protocol.MethodSessionStart, protocol.MethodSessionAttach, protocol.MethodSessionDetach,
				protocol.MethodSessionCancel, protocol.MethodPermissionRespond, protocol.MethodAskUserRespond,
				protocol.MethodDaemonPing, protocol.MethodDaemonStatus, protocol.MethodConversationStart,
				protocol.MethodConversationResume, protocol.MethodConversationSubmit, protocol.MethodConversationUpdateQueued,
				protocol.MethodConversationSync, protocol.MethodConversationWorkspaces, protocol.MethodConversationList,
				protocol.MethodConversationCompact, protocol.MethodConversationContext, protocol.MethodConversationSetConfig,
				protocol.MethodConversationInjectNote, protocol.MethodConversationCheckpoints, protocol.MethodConversationRewind,
				protocol.MethodConversationFork, protocol.MethodConversationRename, protocol.MethodConversationSideQuestion,
				protocol.MethodConversationArchive, protocol.MethodConversationDelete, protocol.MethodBGShellList,
				protocol.MethodBGShellKill, protocol.MethodTurnInterrupt, protocol.MethodOutputRead, protocol.MethodDiffInspect,
				protocol.MethodCronStatus, protocol.MethodMCPStatus, protocol.MethodMCPReconnect,
			}})
			_ = client.Send(res)
		}

	case protocol.MethodDaemonStop:
		if msg.ID != nil {
			res, _ := protocol.NewResponse(*msg.ID, map[string]string{"status": "shutting_down"})
			_ = client.Send(res)
		}
		go func() {
			time.Sleep(50 * time.Millisecond)
			_ = s.Stop()
		}()

	case protocol.MethodSessionStart:
		if msg.ID == nil {
			return
		}
		var params protocol.SessionStartParams
		if err := json.Unmarshal(msg.Params, &params); err != nil {
			errRes := protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInvalidParams, "invalid session.start params", err.Error())
			_ = client.Send(errRes)
			return
		}

		worker, err := s.sessionMgr.StartSession(s.ctx, params, client)
		if err != nil {
			errRes := protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInternalError, "failed to start session", err.Error())
			_ = client.Send(errRes)
			return
		}

		client.sessMu.Lock()
		client.activeSess[worker.SessionID()] = worker
		client.sessMu.Unlock()

		res, _ := protocol.NewResponse(*msg.ID, protocol.SessionStartResult{
			SessionID: worker.SessionID(),
		})
		_ = client.Send(res)

	case protocol.MethodConversationStart:
		if msg.ID == nil {
			return
		}
		var params protocol.ConversationStartParams
		if err := json.Unmarshal(msg.Params, &params); err != nil {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInvalidParams, "invalid conversation.start params", err.Error()))
			return
		}
		worker, result, err := s.sessionMgr.StartConversation(s.ctx, params, client)
		if err != nil {
			code := protocol.ErrCodeInternalError
			if errors.Is(err, persistence.ErrSubmissionConflict) {
				code = protocol.ErrCodeConflict
			}
			if params.StartID == "" || params.SubmissionID == "" || params.Prompt == "" {
				code = protocol.ErrCodeInvalidParams
			}
			_ = client.Send(protocol.NewErrorResponse(msg.ID, code, "failed to start conversation", err.Error()))
			return
		}
		client.sessMu.Lock()
		client.activeConversations[worker.ConversationID()] = worker
		client.sessMu.Unlock()
		res, _ := protocol.NewResponse(*msg.ID, result)
		_ = client.Send(res)

	case protocol.MethodConversationResume:
		if msg.ID == nil {
			return
		}
		var params protocol.ConversationResumeParams
		if err := json.Unmarshal(msg.Params, &params); err != nil || params.WorkspaceDir == "" {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInvalidParams, "invalid conversation.resume params", nil))
			return
		}
		worker, record, err := s.sessionMgr.ResumeConversation(s.ctx, params, client)
		if errors.Is(err, errPolicyMismatch) {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInvalidParams, errPolicyMismatch.Error(), nil))
			return
		}
		if err != nil {
			code := protocol.ErrCodeInternalError
			if errors.Is(err, persistence.ErrSessionNotFound) {
				code = protocol.ErrCodeSessionNotFound
			}
			_ = client.Send(protocol.NewErrorResponse(msg.ID, code, "failed to resume conversation", err.Error()))
			return
		}
		client.sessMu.Lock()
		client.activeConversations[worker.ConversationID()] = worker
		client.sessMu.Unlock()
		syncResult, _, syncErr := worker.Sync(s.ctx, protocol.ConversationSyncParams{ConversationID: worker.ConversationID()}, client)
		if syncErr != nil {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInternalError, "failed to sync resumed conversation", syncErr.Error()))
			return
		}
		result := protocol.ConversationResumeResult{
			ConversationID: worker.ConversationID(), SessionID: worker.ConversationID(),
			WorkspaceDir: record.WorkingDir, Task: record.Task, HistoryRevision: syncResult.HistoryRevision,
			State: worker.State(), Role: syncResult.Role,
		}
		res, _ := protocol.NewResponse(*msg.ID, result)
		_ = client.Send(res)

	case protocol.MethodConversationSubmit:
		if msg.ID == nil {
			return
		}
		var params protocol.ConversationSubmitParams
		if err := json.Unmarshal(msg.Params, &params); err != nil {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInvalidParams, "invalid conversation.submit params", err.Error()))
			return
		}
		worker, ok := s.sessionMgr.GetConversation(params.ConversationID)
		if !ok {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeSessionNotFound, fmt.Sprintf("conversation %s not found", params.ConversationID), nil))
			return
		}
		if !worker.IsController(client) {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodePermissionDenied, "only the conversation controller may submit prompts", nil))
			return
		}
		if len(params.Images) > 0 {
			parts := make([]provider.ImagePart, 0, len(params.Images))
			for _, img := range params.Images {
				parts = append(parts, provider.ImagePart{
					MIMEType:   img.MIMEType,
					Base64Data: img.Base64Data,
					Filename:   img.Filename,
				})
			}
			if err := worker.AttachImages(parts); err != nil {
				_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInternalError, "failed to attach images", err.Error()))
				return
			}
		}
		record, existing, err := worker.Submit(s.ctx, &persistence.SubmissionRecord{
			ConversationID: params.ConversationID, SubmissionID: params.SubmissionID,
			Prompt: params.Prompt, Mode: persistence.SubmissionMode(params.Mode),
		})
		if err != nil {
			code := protocol.ErrCodeInvalidParams
			if errors.Is(err, persistence.ErrSubmissionConflict) {
				code = protocol.ErrCodeConflict
			}
			_ = client.Send(protocol.NewErrorResponse(msg.ID, code, "failed to submit conversation prompt", err.Error()))
			return
		}
		turnID := ""
		if record.TurnID != nil {
			turnID = *record.TurnID
		}
		res, _ := protocol.NewResponse(*msg.ID, protocol.ConversationSubmitResult{
			ConversationID: params.ConversationID, SubmissionID: record.SubmissionID,
			Sequence: record.Sequence, Status: string(record.Status), TurnID: turnID, Existing: existing,
		})
		_ = client.Send(res)

	case protocol.MethodConversationUpdateQueued:
		if msg.ID == nil {
			return
		}
		var params protocol.ConversationUpdateQueuedParams
		if err := json.Unmarshal(msg.Params, &params); err != nil || params.ConversationID == "" || params.SubmissionID == "" {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInvalidParams, "invalid conversation.updateQueued params", nil))
			return
		}
		worker, ok := s.sessionMgr.GetConversation(params.ConversationID)
		if !ok {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeSessionNotFound, fmt.Sprintf("conversation %s not found", params.ConversationID), nil))
			return
		}
		if !worker.IsController(client) {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodePermissionDenied, "only the conversation controller may update queued prompts", nil))
			return
		}
		record, err := worker.UpdateQueuedPrompt(s.ctx, params.SubmissionID, params.Prompt)
		if err != nil {
			code := protocol.ErrCodeInternalError
			if errors.Is(err, persistence.ErrSubmissionNotFound) {
				code = protocol.ErrCodeSessionNotFound
			} else if errors.Is(err, persistence.ErrSubmissionNotEditable) {
				code = protocol.ErrCodeConflict
			}
			_ = client.Send(protocol.NewErrorResponse(msg.ID, code, "failed to update queued conversation prompt", err.Error()))
			return
		}
		turnID := ""
		if record.TurnID != nil {
			turnID = *record.TurnID
		}
		res, _ := protocol.NewResponse(*msg.ID, protocol.ConversationUpdateQueuedResult{
			ConversationID: record.ConversationID, SubmissionID: record.SubmissionID, Prompt: record.Prompt,
			Mode: string(record.Mode), PayloadFingerprint: record.PayloadFingerprint, Sequence: record.Sequence,
			Status: string(record.Status), TurnID: turnID,
		})
		_ = client.Send(res)

	case protocol.MethodConversationSync:
		if msg.ID == nil {
			return
		}
		var params protocol.ConversationSyncParams
		if err := json.Unmarshal(msg.Params, &params); err != nil || params.ConversationID == "" {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInvalidParams, "invalid conversation.sync params", nil))
			return
		}
		worker, ok := s.sessionMgr.GetConversation(params.ConversationID)
		if !ok {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeSessionNotFound, "conversation worker is not resident; resume the conversation first", nil))
			return
		}
		client.sessMu.Lock()
		client.activeConversations[params.ConversationID] = worker
		client.sessMu.Unlock()
		result, _, err := worker.Sync(s.ctx, params, client)
		if err != nil {
			if errors.Is(err, errInvalidConversationPageToken) {
				_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInvalidParams, "invalid conversation.sync page token", nil))
				return
			}
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInternalError, "conversation sync failed", err.Error()))
			return
		}
		res, _ := protocol.NewResponse(*msg.ID, result)
		_ = client.Send(res)

	case protocol.MethodOutputRead:
		if msg.ID == nil {
			return
		}
		var params protocol.OutputReadParams
		if err := json.Unmarshal(msg.Params, &params); err != nil || params.ConversationID == "" || params.OutputRef == "" {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInvalidParams, "invalid output.read params", nil))
			return
		}
		worker, ok := s.sessionMgr.GetConversation(params.ConversationID)
		if !ok {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeSessionNotFound, "conversation worker is not resident; resume the conversation first", nil))
			return
		}
		result, err := worker.ReadOutput(params)
		if err != nil {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInvalidParams, "output read failed", err.Error()))
			return
		}
		res, _ := protocol.NewResponse(*msg.ID, result)
		_ = client.Send(res)

	case protocol.MethodDiffInspect:
		if msg.ID == nil {
			return
		}
		var params protocol.DiffInspectParams
		if err := json.Unmarshal(msg.Params, &params); err != nil || params.ConversationID == "" {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInvalidParams, "invalid diff.inspect params", nil))
			return
		}
		worker, ok := s.sessionMgr.GetConversation(params.ConversationID)
		if !ok {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeSessionNotFound, "conversation worker is not resident; resume the conversation first", nil))
			return
		}
		result, err := worker.InspectDiff(s.ctx)
		if err != nil {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInternalError, "diff inspection failed", err.Error()))
			return
		}
		res, _ := protocol.NewResponse(*msg.ID, result)
		_ = client.Send(res)

	case protocol.MethodConversationWorkspaces:
		if msg.ID == nil {
			return
		}
		var params protocol.ConversationListWorkspacesParams
		if len(msg.Params) > 0 {
			if err := json.Unmarshal(msg.Params, &params); err != nil {
				_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInvalidParams, "invalid workspace list params", err.Error()))
				return
			}
		}
		workspaces, err := s.sessionMgr.ListConversationWorkspaces(s.ctx, params.Limit)
		if err != nil {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInternalError, "failed to list conversation workspaces", err.Error()))
			return
		}
		res, _ := protocol.NewResponse(*msg.ID, protocol.ConversationListWorkspacesResult{Workspaces: workspaces})
		_ = client.Send(res)

	case protocol.MethodConversationList:
		if msg.ID == nil {
			return
		}
		var params protocol.ConversationListParams
		if err := json.Unmarshal(msg.Params, &params); err != nil || params.WorkspaceDir == "" {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInvalidParams, "invalid conversation.list params", nil))
			return
		}
		conversations, err := s.sessionMgr.ListConversations(s.ctx, params.WorkspaceDir, params.Limit)
		if err != nil {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInternalError, "failed to list conversations", err.Error()))
			return
		}
		res, _ := protocol.NewResponse(*msg.ID, protocol.ConversationListResult{Conversations: conversations})
		_ = client.Send(res)

	case protocol.MethodConversationCompact:
		if msg.ID == nil {
			return
		}
		var params protocol.ConversationCompactParams
		if err := json.Unmarshal(msg.Params, &params); err != nil || params.ConversationID == "" {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInvalidParams, "invalid conversation.compact params", nil))
			return
		}
		worker, ok := s.sessionMgr.GetConversation(params.ConversationID)
		if !ok {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeSessionNotFound, "conversation not found", nil))
			return
		}
		if !worker.IsController(client) {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodePermissionDenied, "only the conversation controller may compact history", nil))
			return
		}
		result, err := worker.Compact(s.ctx, params.Instructions)
		if err != nil {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInternalError, "conversation compaction failed", err.Error()))
			return
		}
		res, _ := protocol.NewResponse(*msg.ID, result)
		_ = client.Send(res)

	case protocol.MethodConversationRename:
		if msg.ID == nil {
			return
		}
		var params protocol.ConversationRenameParams
		if err := json.Unmarshal(msg.Params, &params); err != nil || params.ConversationID == "" || params.Title == "" {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInvalidParams, "invalid conversation.rename params", nil))
			return
		}
		worker, ok := s.sessionMgr.GetConversation(params.ConversationID)
		if !ok {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeSessionNotFound, "conversation not found", nil))
			return
		}
		if !worker.IsController(client) {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodePermissionDenied, "only the conversation controller may rename a conversation", nil))
			return
		}
		result, err := worker.Rename(s.ctx, params.Title)
		if err != nil {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInternalError, "conversation rename failed", err.Error()))
			return
		}
		res, _ := protocol.NewResponse(*msg.ID, result)
		_ = client.Send(res)

	case protocol.MethodConversationSideQuestion:
		if msg.ID == nil {
			return
		}
		var params protocol.ConversationSideQuestionParams
		if err := json.Unmarshal(msg.Params, &params); err != nil || params.ConversationID == "" || params.Question == "" {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInvalidParams, "invalid conversation.sideQuestion params", nil))
			return
		}
		worker, ok := s.sessionMgr.GetConversation(params.ConversationID)
		if !ok {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeSessionNotFound, "conversation not found", nil))
			return
		}
		if !worker.IsController(client) {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodePermissionDenied, "only the conversation controller may ask a side question", nil))
			return
		}
		result, err := worker.SideQuestion(s.ctx, params.Question)
		if err != nil {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInternalError, "side question failed", err.Error()))
			return
		}
		res, _ := protocol.NewResponse(*msg.ID, result)
		_ = client.Send(res)

	case protocol.MethodConversationArchive:
		if msg.ID == nil {
			return
		}
		var params protocol.ConversationArchiveParams
		if err := json.Unmarshal(msg.Params, &params); err != nil || params.ConversationID == "" {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInvalidParams, "invalid conversation.archive params", nil))
			return
		}
		if worker, ok := s.sessionMgr.GetConversation(params.ConversationID); ok && !worker.IsController(client) {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodePermissionDenied, "only the conversation controller may archive a conversation", nil))
			return
		}
		if err := s.sessionMgr.ArchiveConversation(s.ctx, params.ConversationID); err != nil {
			code := protocol.ErrCodeInternalError
			if errors.Is(err, persistence.ErrSessionNotFound) {
				code = protocol.ErrCodeSessionNotFound
			}
			_ = client.Send(protocol.NewErrorResponse(msg.ID, code, "conversation archive failed", err.Error()))
			return
		}
		res, _ := protocol.NewResponse(*msg.ID, protocol.ConversationArchiveResult{ConversationID: params.ConversationID, Status: "archived"})
		_ = client.Send(res)

	case protocol.MethodConversationDelete:
		if msg.ID == nil {
			return
		}
		var params protocol.ConversationDeleteParams
		if err := json.Unmarshal(msg.Params, &params); err != nil || params.ConversationID == "" {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInvalidParams, "invalid conversation.delete params", nil))
			return
		}
		if worker, ok := s.sessionMgr.GetConversation(params.ConversationID); ok && !worker.IsController(client) {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodePermissionDenied, "only the conversation controller may delete a conversation", nil))
			return
		}
		if err := s.sessionMgr.DeleteConversation(s.ctx, params.ConversationID); err != nil {
			code := protocol.ErrCodeInternalError
			if errors.Is(err, persistence.ErrSessionNotFound) {
				code = protocol.ErrCodeSessionNotFound
			}
			_ = client.Send(protocol.NewErrorResponse(msg.ID, code, "conversation delete failed", err.Error()))
			return
		}
		res, _ := protocol.NewResponse(*msg.ID, protocol.ConversationDeleteResult{ConversationID: params.ConversationID, Status: "deleted"})
		_ = client.Send(res)

	case protocol.MethodBGShellList:
		if msg.ID == nil {
			return
		}
		var params protocol.BGShellListParams
		if err := json.Unmarshal(msg.Params, &params); err != nil || params.ConversationID == "" {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInvalidParams, "invalid bg_shell.list params", nil))
			return
		}
		worker, ok := s.sessionMgr.GetConversation(params.ConversationID)
		if !ok {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeSessionNotFound, "conversation not found", nil))
			return
		}
		result, err := worker.ListBGShells()
		if err != nil {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInternalError, "list background shells failed", err.Error()))
			return
		}
		res, _ := protocol.NewResponse(*msg.ID, result)
		_ = client.Send(res)

	case protocol.MethodBGShellKill:
		if msg.ID == nil {
			return
		}
		var params protocol.BGShellKillParams
		if err := json.Unmarshal(msg.Params, &params); err != nil || params.ConversationID == "" || params.JobID == "" {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInvalidParams, "invalid bg_shell.kill params", nil))
			return
		}
		worker, ok := s.sessionMgr.GetConversation(params.ConversationID)
		if !ok {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeSessionNotFound, "conversation not found", nil))
			return
		}
		if !worker.IsController(client) {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodePermissionDenied, "only the conversation controller may kill background shells", nil))
			return
		}
		result, err := worker.KillBGShell(params.JobID)
		if err != nil {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInternalError, "kill background shell failed", err.Error()))
			return
		}
		res, _ := protocol.NewResponse(*msg.ID, result)
		_ = client.Send(res)

	case protocol.MethodAskUserRespond:
		if msg.ID == nil {
			return
		}
		var params protocol.AskUserRespondParams
		if err := json.Unmarshal(msg.Params, &params); err != nil || params.ConversationID == "" {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInvalidParams, "invalid ask_user.respond params", nil))
			return
		}
		client.sessMu.Lock()
		worker := client.activeConversations[params.ConversationID]
		client.sessMu.Unlock()
		if worker == nil {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeSessionNotFound, "conversation is not attached to this client", nil))
			return
		}
		if !worker.IsController(client) {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodePermissionDenied, "only the conversation controller may respond to ask_user requests", nil))
			return
		}
		if err := worker.RespondAskUser(client, params); err != nil {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeConflict, err.Error(), nil))
			return
		}
		if msg.ID != nil {
			res, _ := protocol.NewResponse(*msg.ID, map[string]string{"status": "responded"})
			_ = client.Send(res)
		}

	case protocol.MethodConversationContext:
		if msg.ID == nil {
			return
		}
		var params protocol.ConversationContextParams
		if err := json.Unmarshal(msg.Params, &params); err != nil || params.ConversationID == "" {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInvalidParams, "invalid conversation.context params", nil))
			return
		}
		worker, ok := s.sessionMgr.GetConversation(params.ConversationID)
		if !ok {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeSessionNotFound, "conversation not found", nil))
			return
		}
		result, err := worker.ContextBreakdown()
		if err != nil {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInternalError, "context breakdown failed", err.Error()))
			return
		}
		res, _ := protocol.NewResponse(*msg.ID, result)
		_ = client.Send(res)

	case protocol.MethodConversationSetConfig:
		if msg.ID == nil {
			return
		}
		var params protocol.ConversationSetConfigParams
		if err := json.Unmarshal(msg.Params, &params); err != nil || params.ConversationID == "" {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInvalidParams, "invalid conversation.setConfig params", nil))
			return
		}
		worker, ok := s.sessionMgr.GetConversation(params.ConversationID)
		if !ok {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeSessionNotFound, "conversation not found", nil))
			return
		}
		if !worker.IsController(client) {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodePermissionDenied, "only the conversation controller may update config", nil))
			return
		}
		result, err := worker.SetConfig(params)
		if err != nil {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInternalError, "failed to update conversation config", err.Error()))
			return
		}
		res, _ := protocol.NewResponse(*msg.ID, result)
		_ = client.Send(res)

	case protocol.MethodConversationInjectNote:
		if msg.ID == nil {
			return
		}
		var params protocol.ConversationInjectNoteParams
		if err := json.Unmarshal(msg.Params, &params); err != nil || params.ConversationID == "" || params.Note == "" {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInvalidParams, "invalid conversation.injectNote params", nil))
			return
		}
		worker, ok := s.sessionMgr.GetConversation(params.ConversationID)
		if !ok {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeSessionNotFound, "conversation not found", nil))
			return
		}
		if !worker.IsController(client) {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodePermissionDenied, "only the conversation controller may inject context notes", nil))
			return
		}
		result, err := worker.InjectNote(s.ctx, params.Note)
		if err != nil {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInternalError, "failed to inject context note", err.Error()))
			return
		}
		res, _ := protocol.NewResponse(*msg.ID, result)
		_ = client.Send(res)

	case protocol.MethodConversationCheckpoints:
		if msg.ID == nil {
			return
		}
		var params protocol.ConversationCheckpointsParams
		if err := json.Unmarshal(msg.Params, &params); err != nil || params.ConversationID == "" {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInvalidParams, "invalid conversation.checkpoints params", nil))
			return
		}
		worker, ok := s.sessionMgr.GetConversation(params.ConversationID)
		if !ok {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeSessionNotFound, "conversation not found", nil))
			return
		}
		result, err := worker.Checkpoints()
		if err != nil {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInternalError, "failed to list checkpoints", err.Error()))
			return
		}
		res, _ := protocol.NewResponse(*msg.ID, result)
		_ = client.Send(res)

	case protocol.MethodConversationRewind:
		if msg.ID == nil {
			return
		}
		var params protocol.ConversationRewindParams
		if err := json.Unmarshal(msg.Params, &params); err != nil || params.ConversationID == "" || params.CheckpointID == "" {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInvalidParams, "invalid conversation.rewind params", nil))
			return
		}
		worker, ok := s.sessionMgr.GetConversation(params.ConversationID)
		if !ok {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeSessionNotFound, "conversation not found", nil))
			return
		}
		if !worker.IsController(client) {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodePermissionDenied, "only the conversation controller may rewind a conversation", nil))
			return
		}
		result, err := worker.Rewind(s.ctx, params)
		if err != nil {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInternalError, "conversation rewind failed", err.Error()))
			return
		}
		res, _ := protocol.NewResponse(*msg.ID, result)
		_ = client.Send(res)

	case protocol.MethodConversationFork:
		if msg.ID == nil {
			return
		}
		var params protocol.ConversationForkParams
		if err := json.Unmarshal(msg.Params, &params); err != nil || params.ConversationID == "" {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInvalidParams, "invalid conversation.fork params", nil))
			return
		}
		if worker, ok := s.sessionMgr.GetConversation(params.ConversationID); ok && !worker.IsController(client) {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodePermissionDenied, "only the conversation controller may fork a conversation", nil))
			return
		}
		result, err := s.sessionMgr.ForkConversation(s.ctx, params)
		if err != nil {
			code := protocol.ErrCodeInternalError
			if errors.Is(err, persistence.ErrSessionNotFound) {
				code = protocol.ErrCodeSessionNotFound
			}
			_ = client.Send(protocol.NewErrorResponse(msg.ID, code, "conversation fork failed", err.Error()))
			return
		}
		res, _ := protocol.NewResponse(*msg.ID, result)
		_ = client.Send(res)

	case protocol.MethodCronStatus:
		if msg.ID == nil {
			return
		}
		res, _ := protocol.NewResponse(*msg.ID, s.cronStatusResult())
		_ = client.Send(res)

	case protocol.MethodMCPStatus:
		if msg.ID == nil {
			return
		}
		result, err := s.sessionMgr.MCPStatus(s.ctx)
		if err != nil {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInternalError, "mcp status failed", err.Error()))
			return
		}
		res, _ := protocol.NewResponse(*msg.ID, result)
		_ = client.Send(res)

	case protocol.MethodMCPReconnect:
		if msg.ID == nil {
			return
		}
		var params protocol.MCPReconnectParams
		if len(msg.Params) > 0 {
			if err := json.Unmarshal(msg.Params, &params); err != nil {
				_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInvalidParams, "invalid mcp.reconnect params", err.Error()))
				return
			}
		}
		result, err := s.sessionMgr.MCPReconnect(s.ctx, params)
		if err != nil {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInternalError, "mcp reconnect failed", err.Error()))
			return
		}
		res, _ := protocol.NewResponse(*msg.ID, result)
		_ = client.Send(res)

	case protocol.MethodTurnInterrupt:
		if msg.ID == nil {
			return
		}
		var params protocol.TurnInterruptParams
		if err := json.Unmarshal(msg.Params, &params); err != nil {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInvalidParams, "invalid turn.interrupt params", err.Error()))
			return
		}
		worker, ok := s.sessionMgr.GetConversation(params.ConversationID)
		if !ok {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeSessionNotFound, "conversation not found", nil))
			return
		}
		if !worker.IsController(client) {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodePermissionDenied, "only the conversation controller may interrupt a turn", nil))
			return
		}
		if err := worker.Interrupt(params.TurnID); err != nil {
			_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInvalidParams, "turn interrupt failed", err.Error()))
			return
		}
		res, _ := protocol.NewResponse(*msg.ID, protocol.TurnInterruptResult{ConversationID: params.ConversationID, TurnID: params.TurnID, Status: "interrupting"})
		_ = client.Send(res)

	case protocol.MethodSessionAttach:
		if msg.ID == nil {
			return
		}
		var params protocol.SessionAttachParams
		if err := json.Unmarshal(msg.Params, &params); err != nil {
			errRes := protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInvalidParams, "invalid session.attach params", err.Error())
			_ = client.Send(errRes)
			return
		}

		worker, ok := s.sessionMgr.GetSession(params.SessionID)
		if !ok {
			errRes := protocol.NewErrorResponse(msg.ID, protocol.ErrCodeSessionNotFound, fmt.Sprintf("session %s not found", params.SessionID), nil)
			_ = client.Send(errRes)
			return
		}

		role, err := worker.Attach(client, params.LastEventID, params.TakeControl)
		if err != nil {
			errRes := protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInternalError, "attach failed", err.Error())
			_ = client.Send(errRes)
			return
		}

		client.sessMu.Lock()
		client.activeSess[worker.SessionID()] = worker
		client.sessMu.Unlock()

		res, _ := protocol.NewResponse(*msg.ID, protocol.SessionAttachResult{
			SessionID: worker.SessionID(),
			Role:      role,
			Active:    worker.IsActive(),
		})
		_ = client.Send(res)

	case protocol.MethodSessionDetach:
		var params protocol.SessionCancelParams
		if err := json.Unmarshal(msg.Params, &params); err == nil && params.SessionID != "" {
			if worker, ok := s.sessionMgr.GetSession(params.SessionID); ok {
				worker.Detach(client)
				client.sessMu.Lock()
				delete(client.activeSess, params.SessionID)
				client.sessMu.Unlock()
			}
		}
		if msg.ID != nil {
			res, _ := protocol.NewResponse(*msg.ID, map[string]string{"status": "detached"})
			_ = client.Send(res)
		}

	case protocol.MethodSessionCancel:
		var params protocol.SessionCancelParams
		if err := json.Unmarshal(msg.Params, &params); err != nil || params.SessionID == "" {
			errRes := protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInvalidParams, "invalid session.cancel params", nil)
			_ = client.Send(errRes)
			return
		}

		worker, ok := s.sessionMgr.GetSession(params.SessionID)
		if !ok {
			errRes := protocol.NewErrorResponse(msg.ID, protocol.ErrCodeSessionNotFound, fmt.Sprintf("session %s not found", params.SessionID), nil)
			_ = client.Send(errRes)
			return
		}

		if !worker.IsController(client) {
			errRes := protocol.NewErrorResponse(msg.ID, protocol.ErrCodePermissionDenied, "permission denied: only the primary controller can cancel this session", nil)
			_ = client.Send(errRes)
			return
		}

		worker.Cancel()

		if msg.ID != nil {
			res, _ := protocol.NewResponse(*msg.ID, map[string]string{"status": "canceled"})
			_ = client.Send(res)
		}

	case protocol.MethodPermissionRespond:
		var params protocol.PermissionRespondParams
		if err := json.Unmarshal(msg.Params, &params); err != nil || params.RequestID == "" ||
			(params.Decision != protocol.DecisionAllowOnce && params.Decision != protocol.DecisionAllowSession && params.Decision != protocol.DecisionDeny) {
			errRes := protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInvalidParams, "invalid permission.respond params", nil)
			_ = client.Send(errRes)
			return
		}

		if params.ConversationID != "" {
			client.sessMu.Lock()
			worker := client.activeConversations[params.ConversationID]
			client.sessMu.Unlock()
			if worker == nil {
				_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeSessionNotFound, "conversation is not attached to this client", nil))
				return
			}
			if !worker.IsController(client) {
				_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodePermissionDenied, "only the conversation controller may respond to permission requests", nil))
				return
			}
			if err := worker.RespondPermission(client, params); err != nil {
				_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeConflict, err.Error(), nil))
				return
			}
		} else {
			if params.Decision == protocol.DecisionAllowSession || params.SessionWhitelist || params.ModifiedArguments != nil || params.CommandPattern != "" {
				_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeInvalidParams, "structured approvals require a conversation session", nil))
				return
			}
			client.sessMu.Lock()
			workers := make([]*SessionWorker, 0, len(client.activeSess))
			for _, worker := range client.activeSess {
				workers = append(workers, worker)
			}
			client.sessMu.Unlock()
			responded := false
			for _, worker := range workers {
				if params.SessionID != "" && worker.sessionID != params.SessionID {
					continue
				}
				if err := worker.RespondPermission(client, params.RequestID, params.Decision == protocol.DecisionAllowOnce); err == nil {
					responded = true
					break
				}
			}
			if !responded {
				_ = client.Send(protocol.NewErrorResponse(msg.ID, protocol.ErrCodeConflict, "no controller-owned session has that pending permission request", nil))
				return
			}
		}

		if msg.ID != nil {
			res, _ := protocol.NewResponse(*msg.ID, map[string]string{"status": "responded"})
			_ = client.Send(res)
		}

	default:
		if msg.ID != nil {
			errRes := protocol.NewErrorResponse(msg.ID, protocol.ErrCodeMethodNotFound, fmt.Sprintf("method %s not found", msg.Method), nil)
			_ = client.Send(errRes)
		}
	}
}

// Done returns a channel that is closed when the daemon server terminates.
func (s *Server) Done() <-chan struct{} {
	return s.shutdownCh
}

func (s *Server) cronStatusResult() protocol.CronStatusResult {
	s.cronMu.RLock()
	sched := s.cronScheduler
	statusCopy := make(map[string]CronJobRunStatus, len(s.cronStatus))
	for k, v := range s.cronStatus {
		statusCopy[k] = v
	}
	s.cronMu.RUnlock()

	seen := make(map[string]struct{}, len(statusCopy))
	entries := make([]protocol.CronJobStatusEntry, 0, len(statusCopy))
	if sched != nil {
		for _, job := range sched.List() {
			seen[job.ID] = struct{}{}
			entry := protocol.CronJobStatusEntry{
				JobID:    job.ID,
				Name:     job.Name,
				Schedule: job.Schedule,
				Paused:   job.Paused,
				Status:   "idle",
			}
			if st, ok := statusCopy[job.ID]; ok {
				entry.SessionID = st.SessionID
				if st.Status != "" {
					entry.Status = st.Status
				}
				if !st.StartedAt.IsZero() {
					entry.StartedAt = st.StartedAt.UTC().Format(time.RFC3339Nano)
				}
				if !st.FinishedAt.IsZero() {
					entry.FinishedAt = st.FinishedAt.UTC().Format(time.RFC3339Nano)
				}
				entry.Error = st.Error
			}
			entries = append(entries, entry)
		}
	}
	for id, st := range statusCopy {
		if _, ok := seen[id]; ok {
			continue
		}
		entry := protocol.CronJobStatusEntry{
			JobID:     id,
			SessionID: st.SessionID,
			Status:    st.Status,
			Error:     st.Error,
		}
		if !st.StartedAt.IsZero() {
			entry.StartedAt = st.StartedAt.UTC().Format(time.RFC3339Nano)
		}
		if !st.FinishedAt.IsZero() {
			entry.FinishedAt = st.FinishedAt.UTC().Format(time.RFC3339Nano)
		}
		entries = append(entries, entry)
	}
	return protocol.CronStatusResult{Jobs: entries}
}

// LSPManager returns the daemon-shared LSP manager hosted by the server's SessionManager.
func (s *Server) LSPManager() *lsp.Manager {
	if s.sessionMgr == nil {
		return nil
	}
	return s.sessionMgr.LSPManager()
}

// MCPManager returns the daemon-shared MCP client manager hosted by the server's SessionManager.
func (s *Server) MCPManager() *mcp.ClientManager {
	if s.sessionMgr == nil {
		return nil
	}
	return s.sessionMgr.MCPManager()
}

// Stop initiates a disciplined two-phase graceful shutdown:
// Phase 1: Notify clients and close socket listener.
// Phase 2: Drain active sessions up to 5 seconds and release file locks.
func (s *Server) Stop() error {
	if !s.closed.CompareAndSwap(false, true) {
		return nil
	}
	defer close(s.shutdownCh)

	s.cancel()

	// Broadcast shutdown notice to all active clients
	shuttingDownNotify, _ := protocol.NewNotification(protocol.NotifyDaemonShuttingDown, map[string]string{
		"message": "daemon is shutting down",
	})
	s.clientsMu.Lock()
	for _, client := range s.clients {
		_ = client.Send(shuttingDownNotify)
		_ = client.Close()
	}
	s.clientsMu.Unlock()

	// Phase 1: Stop accepting connections and unlink socket
	_ = s.socketMgr.Close()

	// Phase 2: Drain active sessions (up to 5 seconds)
	s.sessionMgr.Drain(5 * time.Second)

	return nil
}
