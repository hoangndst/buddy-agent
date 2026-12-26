// Package client provides IPC client bindings for interacting with the buddy-agent daemon.
package client

import (
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"os/exec"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hoangndst/buddy-agent/internal/daemon"
	"github.com/hoangndst/buddy-agent/internal/daemon/protocol"
	"github.com/hoangndst/buddy-agent/internal/daemon/security"
	"github.com/hoangndst/buddy-agent/internal/policy"
)

// Client coordinates communication with a local buddy-agent background daemon over Unix domain socket.
type Client struct {
	sockPath              string
	conn                  net.Conn
	codec                 *protocol.StreamCodec
	reqCounter            atomic.Uint64
	mu                    sync.Mutex
	pendingReqs           map[string]chan *protocol.JSONRPCMessage
	eventsCh              chan protocol.SessionEventNotification
	conversationEventsCh  chan protocol.SessionEventNotification
	conversationEventGap  atomic.Bool
	conversationEventGaps chan struct{}
	conversationEvictions chan string
	permissionCh          chan protocol.PermissionRequestNotification
	askUserCh             chan protocol.AskUserRequestNotification
	closed                atomic.Bool
}

var errUntrustedDaemon = errors.New("cannot verify daemon identity")

// Connect attempts to establish a connection to an active daemon at sockPath.
func Connect(sockPath string) (*Client, error) {
	if sockPath == "" {
		sockPath = daemon.GetDefaultSocketPath()
	}

	conn, err := net.DialTimeout("unix", sockPath, 200*time.Millisecond)
	if err != nil {
		return nil, fmt.Errorf("failed to connect to daemon at %s: %w", sockPath, err)
	}

	if err := security.VerifyPeerCredentials(conn); err != nil {
		_ = conn.Close()
		return nil, fmt.Errorf("%w: %v", errUntrustedDaemon, err)
	}

	c := &Client{
		sockPath:              sockPath,
		conn:                  conn,
		codec:                 protocol.NewStreamCodec(conn, conn),
		pendingReqs:           make(map[string]chan *protocol.JSONRPCMessage),
		eventsCh:              make(chan protocol.SessionEventNotification, 2048),
		conversationEventsCh:  make(chan protocol.SessionEventNotification, 2048),
		conversationEventGaps: make(chan struct{}, 1),
		conversationEvictions: make(chan string, 16),
		permissionCh:          make(chan protocol.PermissionRequestNotification, 128),
		askUserCh:             make(chan protocol.AskUserRequestNotification, 32),
	}

	go c.readPump()
	return c, nil
}

// ConnectOrSpawn attempts to connect to an existing daemon, or auto-spawns one in the background.
func ConnectOrSpawn(sockPath string) (*Client, error) {
	if sockPath == "" {
		sockPath = daemon.GetDefaultSocketPath()
	}

	// 1. Try immediate connect
	c, err := Connect(sockPath)
	if err == nil {
		return c, nil
	}

	if errors.Is(err, errUntrustedDaemon) {
		return nil, err
	}
	// 2. Spawn daemon process in detached background mode
	execPath, err := os.Executable()
	if err != nil {
		execPath = os.Args[0]
	}

	cmdArgs := []string{"daemon", "start", "--detach"}
	if sockPath != "" {
		cmdArgs = append(cmdArgs, "--socket", sockPath)
	}
	cmd := exec.Command(execPath, cmdArgs...)
	SetDetachedProcess(cmd)
	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("failed to auto-spawn daemon: %w", err)
	}

	// 3. Poll socket with backoff up to 2.5 seconds
	deadline := time.Now().Add(2500 * time.Millisecond)
	sleepInterval := 10 * time.Millisecond

	for time.Now().Before(deadline) {
		time.Sleep(sleepInterval)
		c, err := Connect(sockPath)
		if err == nil {
			return c, nil
		}
		if errors.Is(err, errUntrustedDaemon) {
			return nil, err
		}
		if sleepInterval < 100*time.Millisecond {
			sleepInterval *= 2
		}
	}

	return nil, fmt.Errorf("timeout waiting for auto-spawned daemon on %s", sockPath)
}

func (c *Client) readPump() {
	defer func() {
		c.closed.Store(true)
		c.mu.Lock()
		for id, ch := range c.pendingReqs {
			close(ch)
			delete(c.pendingReqs, id)
		}
		c.mu.Unlock()
		close(c.eventsCh)
		close(c.conversationEventsCh)
		close(c.conversationEventGaps)
		close(c.permissionCh)
		close(c.askUserCh)
	}()

	for {
		msg, err := c.codec.ReadMessage()
		if err != nil {
			return
		}

		if msg.ID != nil {
			// Response to pending request
			c.mu.Lock()
			ch, ok := c.pendingReqs[*msg.ID]
			if ok {
				delete(c.pendingReqs, *msg.ID)
			}
			c.mu.Unlock()

			if ok {
				ch <- msg
			}
			continue
		}

		// Server notification
		switch msg.Method {
		case protocol.NotifySessionEvent:
			var notify protocol.SessionEventNotification
			if err := json.Unmarshal(msg.Params, &notify); err == nil {
				select {
				case c.eventsCh <- notify:
				default:
					// Evict oldest unconsumed event to make room for newest events (especially terminal completion)
					select {
					case <-c.eventsCh:
					default:
					}
					select {
					case c.eventsCh <- notify:
					default:
					}
				}
			}
		case protocol.NotifyConversationEvent:
			var notify protocol.SessionEventNotification
			if err := json.Unmarshal(msg.Params, &notify); err == nil {
				select {
				case c.conversationEventsCh <- notify:
				default:
					// Signal loss explicitly so the consumer can call conversation.sync.
					c.conversationEventGap.Store(true)
					select {
					case c.conversationEventGaps <- struct{}{}:
					default:
					}
					select {
					case <-c.conversationEventsCh:
					default:
					}
					select {
					case c.conversationEventsCh <- notify:
					default:
					}
				}
			}
		case protocol.NotifyConversationEvicted:
			var notify struct {
				ConversationID string `json:"conversation_id"`
			}
			if json.Unmarshal(msg.Params, &notify) == nil && notify.ConversationID != "" {
				select {
				case c.conversationEvictions <- notify.ConversationID:
				default:
				}
			}
		case protocol.NotifyPermissionRequired:
			var req protocol.PermissionRequestNotification
			if err := json.Unmarshal(msg.Params, &req); err == nil {
				select {
				case c.permissionCh <- req:
				default:
				}
			}
		case protocol.NotifyAskUserRequested:
			var req protocol.AskUserRequestNotification
			if err := json.Unmarshal(msg.Params, &req); err == nil {
				select {
				case c.askUserCh <- req:
				default:
				}
			}
		}
	}
}

func (c *Client) cleanup() {
	if c.closed.CompareAndSwap(false, true) {
		_ = c.conn.Close()
	}
}

func (c *Client) call(method string, params any) (*protocol.JSONRPCMessage, error) {
	if c.closed.Load() {
		return nil, errors.New("client connection closed")
	}

	id := fmt.Sprintf("c_%d", c.reqCounter.Add(1))
	req, err := protocol.NewRequest(id, method, params)
	if err != nil {
		return nil, err
	}

	respCh := make(chan *protocol.JSONRPCMessage, 1)
	c.mu.Lock()
	c.pendingReqs[id] = respCh
	c.mu.Unlock()

	if err := c.codec.WriteMessage(req); err != nil {
		c.mu.Lock()
		delete(c.pendingReqs, id)
		c.mu.Unlock()
		return nil, fmt.Errorf("failed to send request %s: %w", method, err)
	}

	select {
	case resp, ok := <-respCh:
		if !ok {
			return nil, errors.New("connection closed while awaiting response")
		}
		if resp.Error != nil {
			return nil, resp.Error
		}
		return resp, nil
	case <-time.After(30 * time.Second):
		c.mu.Lock()
		delete(c.pendingReqs, id)
		c.mu.Unlock()
		return nil, fmt.Errorf("timeout waiting for response to %s", method)
	}
}

// Ping checks daemon liveness.
func (c *Client) Ping() error {
	_, err := c.call(protocol.MethodDaemonPing, nil)
	return err
}

// Status returns current daemon status metrics.
func (c *Client) Status() (*protocol.DaemonStatusResult, error) {
	resp, err := c.call(protocol.MethodDaemonStatus, nil)
	if err != nil {
		return nil, err
	}
	var res protocol.DaemonStatusResult
	if err := json.Unmarshal(resp.Result, &res); err != nil {
		return nil, fmt.Errorf("failed to unmarshal status result: %w", err)
	}
	return &res, nil
}

// StopDaemon instructs the daemon to initiate graceful shutdown.
func (c *Client) StopDaemon() error {
	_, err := c.call(protocol.MethodDaemonStop, nil)
	return err
}

// StartSession initiates a new agent task.
func (c *Client) StartSession(params protocol.SessionStartParams) (string, error) {
	if err := c.validatePolicy(params.Policy); err != nil {
		return "", err
	}
	resp, err := c.call(protocol.MethodSessionStart, params)
	if err != nil {
		return "", err
	}
	var res protocol.SessionStartResult
	if err := json.Unmarshal(resp.Result, &res); err != nil {
		return "", fmt.Errorf("failed to unmarshal session.start result: %w", err)
	}
	return res.SessionID, nil
}

// StartConversation creates a durable interactive conversation.
func (c *Client) StartConversation(params protocol.ConversationStartParams) (*protocol.ConversationStartResult, error) {
	if err := c.validatePolicy(params.Policy); err != nil {
		return nil, err
	}
	resp, err := c.call(protocol.MethodConversationStart, params)
	if err != nil {
		return nil, err
	}
	var result protocol.ConversationStartResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return nil, fmt.Errorf("failed to unmarshal conversation.start result: %w", err)
	}
	return &result, nil
}

// ResumeConversation attaches to a conversation and returns its current state.
func (c *Client) ResumeConversation(params protocol.ConversationResumeParams) (*protocol.ConversationResumeResult, error) {
	if err := c.validatePolicy(params.Policy); err != nil {
		return nil, err
	}
	resp, err := c.call(protocol.MethodConversationResume, params)
	if err != nil {
		return nil, err
	}
	var result protocol.ConversationResumeResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return nil, fmt.Errorf("failed to unmarshal conversation.resume result: %w", err)
	}
	return &result, nil
}

func (c *Client) validatePolicy(p policy.Policy) error {
	if err := p.Validate(); err != nil {
		return err
	}
	if p == (policy.Policy{}) {
		return nil
	}
	caps, err := c.Capabilities()
	if err != nil {
		return err
	}
	if !caps.ExecutionPolicy {
		return errors.New("the connected daemon does not support execution policies; restart Buddy to update the daemon")
	}
	return nil
}

// SyncConversation reads a durable transcript page and synchronization watermark.
func (c *Client) SyncConversation(params protocol.ConversationSyncParams) (*protocol.ConversationSyncResult, error) {
	resp, err := c.call(protocol.MethodConversationSync, params)
	if err != nil {
		return nil, err
	}
	var result protocol.ConversationSyncResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return nil, fmt.Errorf("failed to unmarshal conversation.sync result: %w", err)
	}
	return &result, nil
}

// Capabilities returns the daemon protocol version and supported methods.
func (c *Client) Capabilities() (*protocol.DaemonCapabilitiesResult, error) {
	resp, err := c.call(protocol.MethodDaemonCapabilities, nil)
	if err != nil {
		return nil, err
	}
	var result protocol.DaemonCapabilitiesResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return nil, fmt.Errorf("failed to unmarshal daemon capabilities: %w", err)
	}
	return &result, nil
}

// ReadOutput fetches one bounded page from a worker-local tool-output reference.
func (c *Client) ReadOutput(params protocol.OutputReadParams) (*protocol.OutputReadResult, error) {
	if err := c.requireCapability(protocol.MethodOutputRead); err != nil {
		return nil, err
	}
	resp, err := c.call(protocol.MethodOutputRead, params)
	if err != nil {
		return nil, err
	}
	var result protocol.OutputReadResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return nil, fmt.Errorf("failed to unmarshal output.read result: %w", err)
	}
	return &result, nil
}

// InspectDiff returns bounded working-tree changes for an active conversation.
func (c *Client) InspectDiff(params protocol.DiffInspectParams) (*protocol.DiffInspectResult, error) {
	if err := c.requireCapability(protocol.MethodDiffInspect); err != nil {
		return nil, err
	}
	resp, err := c.call(protocol.MethodDiffInspect, params)
	if err != nil {
		return nil, err
	}
	var result protocol.DiffInspectResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return nil, fmt.Errorf("failed to unmarshal diff.inspect result: %w", err)
	}
	return &result, nil
}

func (c *Client) requireCapability(method string) error {
	capabilities, err := c.Capabilities()
	if err != nil {
		return err
	}
	for _, supported := range capabilities.Methods {
		if supported == method {
			return nil
		}
	}
	return fmt.Errorf("the connected daemon does not support %s; restart Buddy to update the daemon", method)
}

// ListConversationWorkspaces returns workspaces with stored conversations.
func (c *Client) ListConversationWorkspaces(limit int) (*protocol.ConversationListWorkspacesResult, error) {
	resp, err := c.call(protocol.MethodConversationWorkspaces, protocol.ConversationListWorkspacesParams{Limit: limit})
	if err != nil {
		return nil, err
	}
	var result protocol.ConversationListWorkspacesResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return nil, fmt.Errorf("failed to unmarshal workspace list: %w", err)
	}
	return &result, nil
}

// ListConversations returns conversations stored for a workspace.
func (c *Client) ListConversations(params protocol.ConversationListParams) (*protocol.ConversationListResult, error) {
	resp, err := c.call(protocol.MethodConversationList, params)
	if err != nil {
		return nil, err
	}
	var result protocol.ConversationListResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return nil, fmt.Errorf("failed to unmarshal conversation list: %w", err)
	}
	return &result, nil
}

// SubmitConversation durably queues a prompt in an existing conversation.
func (c *Client) SubmitConversation(params protocol.ConversationSubmitParams) (*protocol.ConversationSubmitResult, error) {
	resp, err := c.call(protocol.MethodConversationSubmit, params)
	if err != nil {
		return nil, err
	}
	var result protocol.ConversationSubmitResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return nil, fmt.Errorf("failed to unmarshal conversation.submit result: %w", err)
	}
	return &result, nil
}

// UpdateQueuedConversation edits an accepted prompt without changing its queue position.
func (c *Client) UpdateQueuedConversation(params protocol.ConversationUpdateQueuedParams) (*protocol.ConversationUpdateQueuedResult, error) {
	resp, err := c.call(protocol.MethodConversationUpdateQueued, params)
	if err != nil {
		return nil, err
	}
	var result protocol.ConversationUpdateQueuedResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return nil, fmt.Errorf("failed to unmarshal conversation.updateQueued result: %w", err)
	}
	return &result, nil
}

// InterruptTurn cancels only the specified active conversation turn.
func (c *Client) InterruptTurn(params protocol.TurnInterruptParams) (*protocol.TurnInterruptResult, error) {
	resp, err := c.call(protocol.MethodTurnInterrupt, params)
	if err != nil {
		return nil, err
	}
	var result protocol.TurnInterruptResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return nil, fmt.Errorf("failed to unmarshal turn.interrupt result: %w", err)
	}
	return &result, nil
}

// CompactConversation triggers immediate context compaction on the conversation engine.
func (c *Client) CompactConversation(params protocol.ConversationCompactParams) (*protocol.ConversationCompactResult, error) {
	resp, err := c.call(protocol.MethodConversationCompact, params)
	if err != nil {
		return nil, err
	}
	var result protocol.ConversationCompactResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return nil, fmt.Errorf("failed to unmarshal conversation.compact result: %w", err)
	}
	return &result, nil
}

// ConversationContext returns live token breakdown and active config for a conversation.
func (c *Client) ConversationContext(params protocol.ConversationContextParams) (*protocol.ConversationContextResult, error) {
	resp, err := c.call(protocol.MethodConversationContext, params)
	if err != nil {
		return nil, err
	}
	var result protocol.ConversationContextResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return nil, fmt.Errorf("failed to unmarshal conversation.context result: %w", err)
	}
	return &result, nil
}

// SetConversationConfig hot-swaps plan mode and/or model name mid-conversation.
func (c *Client) SetConversationConfig(params protocol.ConversationSetConfigParams) (*protocol.ConversationSetConfigResult, error) {
	resp, err := c.call(protocol.MethodConversationSetConfig, params)
	if err != nil {
		return nil, err
	}
	var result protocol.ConversationSetConfigResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return nil, fmt.Errorf("failed to unmarshal conversation.setConfig result: %w", err)
	}
	return &result, nil
}

// InjectConversationNote injects a bounded context note into the active conversation history.
func (c *Client) InjectConversationNote(params protocol.ConversationInjectNoteParams) (*protocol.ConversationInjectNoteResult, error) {
	resp, err := c.call(protocol.MethodConversationInjectNote, params)
	if err != nil {
		return nil, err
	}
	var result protocol.ConversationInjectNoteResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return nil, fmt.Errorf("failed to unmarshal conversation.injectNote result: %w", err)
	}
	return &result, nil
}

// ListConversationCheckpoints lists captured shadow-git checkpoints for a conversation.
func (c *Client) ListConversationCheckpoints(params protocol.ConversationCheckpointsParams) (*protocol.ConversationCheckpointsResult, error) {
	resp, err := c.call(protocol.MethodConversationCheckpoints, params)
	if err != nil {
		return nil, err
	}
	var result protocol.ConversationCheckpointsResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return nil, fmt.Errorf("failed to unmarshal conversation.checkpoints result: %w", err)
	}
	return &result, nil
}

// RewindConversation rewinds workspace files and/or conversation context to a checkpoint.
func (c *Client) RewindConversation(params protocol.ConversationRewindParams) (*protocol.ConversationRewindResult, error) {
	resp, err := c.call(protocol.MethodConversationRewind, params)
	if err != nil {
		return nil, err
	}
	var result protocol.ConversationRewindResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return nil, fmt.Errorf("failed to unmarshal conversation.rewind result: %w", err)
	}
	return &result, nil
}

// ForkConversation clones a conversation into a new independent conversation ID.
func (c *Client) ForkConversation(params protocol.ConversationForkParams) (*protocol.ConversationForkResult, error) {
	resp, err := c.call(protocol.MethodConversationFork, params)
	if err != nil {
		return nil, err
	}
	var result protocol.ConversationForkResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return nil, fmt.Errorf("failed to unmarshal conversation.fork result: %w", err)
	}
	return &result, nil
}

// RenameConversation updates the display title of a conversation.
func (c *Client) RenameConversation(params protocol.ConversationRenameParams) (*protocol.ConversationRenameResult, error) {
	resp, err := c.call(protocol.MethodConversationRename, params)
	if err != nil {
		return nil, err
	}
	var result protocol.ConversationRenameResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return nil, fmt.Errorf("failed to unmarshal conversation.rename result: %w", err)
	}
	return &result, nil
}

// SideQuestion answers an ephemeral /btw question without mutating conversation history.
func (c *Client) SideQuestion(params protocol.ConversationSideQuestionParams) (*protocol.ConversationSideQuestionResult, error) {
	resp, err := c.call(protocol.MethodConversationSideQuestion, params)
	if err != nil {
		return nil, err
	}
	var result protocol.ConversationSideQuestionResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return nil, fmt.Errorf("failed to unmarshal conversation.sideQuestion result: %w", err)
	}
	return &result, nil
}

// ArchiveConversation archives a conversation in persistence.
func (c *Client) ArchiveConversation(params protocol.ConversationArchiveParams) (*protocol.ConversationArchiveResult, error) {
	resp, err := c.call(protocol.MethodConversationArchive, params)
	if err != nil {
		return nil, err
	}
	var result protocol.ConversationArchiveResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return nil, fmt.Errorf("failed to unmarshal conversation.archive result: %w", err)
	}
	return &result, nil
}

// DeleteConversation permanently deletes a conversation.
func (c *Client) DeleteConversation(params protocol.ConversationDeleteParams) (*protocol.ConversationDeleteResult, error) {
	resp, err := c.call(protocol.MethodConversationDelete, params)
	if err != nil {
		return nil, err
	}
	var result protocol.ConversationDeleteResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return nil, fmt.Errorf("failed to unmarshal conversation.delete result: %w", err)
	}
	return &result, nil
}

// ListBGShells returns background shell jobs for a conversation.
func (c *Client) ListBGShells(params protocol.BGShellListParams) (*protocol.BGShellListResult, error) {
	resp, err := c.call(protocol.MethodBGShellList, params)
	if err != nil {
		return nil, err
	}
	var result protocol.BGShellListResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return nil, fmt.Errorf("failed to unmarshal bg_shell.list result: %w", err)
	}
	return &result, nil
}

// KillBGShell terminates a background shell job in a conversation.
func (c *Client) KillBGShell(params protocol.BGShellKillParams) (*protocol.BGShellKillResult, error) {
	resp, err := c.call(protocol.MethodBGShellKill, params)
	if err != nil {
		return nil, err
	}
	var result protocol.BGShellKillResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return nil, fmt.Errorf("failed to unmarshal bg_shell.kill result: %w", err)
	}
	return &result, nil
}

// CronStatus returns the daemon's cron scheduler jobs and latest run outcomes.
func (c *Client) CronStatus() (*protocol.CronStatusResult, error) {
	resp, err := c.call(protocol.MethodCronStatus, nil)
	if err != nil {
		return nil, err
	}
	var result protocol.CronStatusResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return nil, fmt.Errorf("failed to unmarshal cron.status result: %w", err)
	}
	return &result, nil
}

// MCPStatus returns live connection statuses and tool/prompt counts for MCP servers.
func (c *Client) MCPStatus() (*protocol.MCPStatusResult, error) {
	resp, err := c.call(protocol.MethodMCPStatus, nil)
	if err != nil {
		return nil, err
	}
	var result protocol.MCPStatusResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return nil, fmt.Errorf("failed to unmarshal mcp.status result: %w", err)
	}
	return &result, nil
}

// MCPReconnect reloads MCP configuration and reconnects the daemon's MCP manager.
func (c *Client) MCPReconnect(params protocol.MCPReconnectParams) (*protocol.MCPReconnectResult, error) {
	resp, err := c.call(protocol.MethodMCPReconnect, params)
	if err != nil {
		return nil, err
	}
	var result protocol.MCPReconnectResult
	if err := json.Unmarshal(resp.Result, &result); err != nil {
		return nil, fmt.Errorf("failed to unmarshal mcp.reconnect result: %w", err)
	}
	return &result, nil
}

// RespondAskUser delivers the user's answer to a pending ask_user_question request.
func (c *Client) RespondAskUser(params protocol.AskUserRespondParams) error {
	_, err := c.call(protocol.MethodAskUserRespond, params)
	return err
}

// AskUserRequests returns the channel receiving interactive ask_user_question requests.
func (c *Client) AskUserRequests() <-chan protocol.AskUserRequestNotification {
	return c.askUserCh
}

// AttachSession attaches to an existing session and replays missed events.
func (c *Client) AttachSession(params protocol.SessionAttachParams) (*protocol.SessionAttachResult, error) {
	resp, err := c.call(protocol.MethodSessionAttach, params)
	if err != nil {
		return nil, err
	}
	var res protocol.SessionAttachResult
	if err := json.Unmarshal(resp.Result, &res); err != nil {
		return nil, fmt.Errorf("failed to unmarshal session.attach result: %w", err)
	}
	return &res, nil
}

// DetachSession detaches client from session without terminating task.
func (c *Client) DetachSession(sessionID string) error {
	_, err := c.call(protocol.MethodSessionDetach, protocol.SessionCancelParams{SessionID: sessionID})
	return err
}

// CancelSession requests immediate cancellation of an active session.
func (c *Client) CancelSession(sessionID string) error {
	_, err := c.call(protocol.MethodSessionCancel, protocol.SessionCancelParams{SessionID: sessionID})
	return err
}

// RespondPermission fulfills a human-in-the-loop tool approval request.
func (c *Client) RespondPermission(requestID string, decision string) error {
	_, err := c.call(protocol.MethodPermissionRespond, protocol.PermissionRespondParams{
		RequestID: requestID,
		Decision:  protocol.PermissionDecision(decision),
	})
	return err
}

// RespondConversationPermission answers a request bound to one conversation and turn.
func (c *Client) RespondConversationPermission(conversationID, turnID, requestID, decision string) error {
	return c.RespondConversationPermissionParams(protocol.PermissionRespondParams{
		ConversationID: conversationID, TurnID: turnID, RequestID: requestID, Decision: protocol.PermissionDecision(decision),
	})
}

// RespondConversationPermissionParams sends a structured decision for one conversation approval.
func (c *Client) RespondConversationPermissionParams(params protocol.PermissionRespondParams) error {
	_, err := c.call(protocol.MethodPermissionRespond, protocol.PermissionRespondParams{
		ConversationID: params.ConversationID, TurnID: params.TurnID, RequestID: params.RequestID, Decision: params.Decision,
		SessionWhitelist: params.SessionWhitelist, CommandPattern: params.CommandPattern,
		ModifiedArguments: params.ModifiedArguments, DenialReason: params.DenialReason,
	})
	return err
}

// Events returns the channel receiving live session event notifications.
func (c *Client) Events() <-chan protocol.SessionEventNotification {
	return c.eventsCh
}

// ConversationEvents returns the channel receiving conversation turn events.
func (c *Client) ConversationEvents() <-chan protocol.SessionEventNotification {
	return c.conversationEventsCh
}

// ConversationEventGaps signals when streamed conversation events have a gap.
func (c *Client) ConversationEventGaps() <-chan struct{} { return c.conversationEventGaps }

// HasConversationEventGap reports whether a streamed event gap is pending.
func (c *Client) HasConversationEventGap() bool { return c.conversationEventGap.Load() }

// ClearConversationEventGap clears the pending event gap marker.
func (c *Client) ClearConversationEventGap() { c.conversationEventGap.Store(false) }

// ConversationEvictions signals that a resident conversation worker was evicted.
func (c *Client) ConversationEvictions() <-chan string { return c.conversationEvictions }

// Permissions returns the channel receiving interactive tool permission requests.
func (c *Client) Permissions() <-chan protocol.PermissionRequestNotification {
	return c.permissionCh
}

// PermissionRequests is an alias used by the conversation UI API.
func (c *Client) PermissionRequests() <-chan protocol.PermissionRequestNotification {
	return c.permissionCh
}

// Close closes the client connection.
func (c *Client) Close() error {
	c.cleanup()
	return nil
}
