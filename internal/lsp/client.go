package lsp

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/hoangndst/buddy-agent/internal/execenv"
)

const (
	maxMessageBytes  = 32 * 1024 * 1024 // 32 MiB safety cap per JSON-RPC frame
	maxStderrBytes   = 16 * 1024        // 16 KiB rolling stderr capture buffer
	defaultStopGrace = 3 * time.Second
)

// ErrClientClosed is returned when a call is attempted on or interrupted by a closed LSP client.
var ErrClientClosed = errors.New("lsp client closed")

// RPCError represents a JSON-RPC 2.0 error object returned by the language server.
type RPCError struct {
	Code    int             `json:"code"`
	Message string          `json:"message"`
	Data    json.RawMessage `json:"data,omitempty"`
}

// Error implements the error interface.
func (e *RPCError) Error() string {
	if e == nil {
		return "<nil>"
	}
	return fmt.Sprintf("lsp rpc error %d: %s", e.Code, e.Message)
}

type rpcMessage struct {
	JSONRPC string          `json:"jsonrpc"`
	ID      json.RawMessage `json:"id,omitempty"`
	Method  string          `json:"method,omitempty"`
	Params  json.RawMessage `json:"params,omitempty"`
	Result  json.RawMessage `json:"result,omitempty"`
	Error   *RPCError       `json:"error,omitempty"`
}

type rpcResponse struct {
	result json.RawMessage
	err    error
}

// NotificationHandler handles incoming JSON-RPC notifications from the server.
type NotificationHandler func(method string, params json.RawMessage)

// Client is a minimal, concurrency-safe JSON-RPC 2.0 over stdio LSP client.
type Client struct {
	reader *bufio.Reader
	writer io.WriteCloser
	closer func() error

	writeMu sync.Mutex
	nextID  atomic.Int64

	mu           sync.Mutex
	pending      map[int64]chan rpcResponse
	closed       bool
	deadErr      error
	notifHandler NotificationHandler

	stderrMu  sync.Mutex
	stderrBuf []byte

	done         chan struct{}
	stderrDone   chan struct{}
	shutdownOnce sync.Once
}

// StartProcess spawns a language server process and attaches a JSON-RPC Client to its stdio.
func StartProcess(ctx context.Context, command string, args []string, dir string, handler NotificationHandler) (*Client, error) {
	cmd := exec.Command(command, args...)
	cmd.Env = execenv.Filter(nil)
	if dir != "" {
		cmd.Dir = dir
	}

	stdin, err := cmd.StdinPipe()
	if err != nil {
		return nil, fmt.Errorf("lsp stdin pipe: %w", err)
	}
	stdout, err := cmd.StdoutPipe()
	if err != nil {
		_ = stdin.Close()
		return nil, fmt.Errorf("lsp stdout pipe: %w", err)
	}
	stderr, err := cmd.StderrPipe()
	if err != nil {
		_ = stdin.Close()
		_ = stdout.Close()
		return nil, fmt.Errorf("lsp stderr pipe: %w", err)
	}

	if err := cmd.Start(); err != nil {
		return nil, fmt.Errorf("start lsp server %q: %w", command, err)
	}

	waitDone := make(chan error, 1)
	go func() {
		waitDone <- cmd.Wait()
	}()

	var closeOnce sync.Once
	closeFn := func() error {
		var closeErr error
		closeOnce.Do(func() {
			_ = stdin.Close()
			select {
			case err := <-waitDone:
				closeErr = err
			case <-time.After(defaultStopGrace):
				if cmd.Process != nil {
					_ = cmd.Process.Kill()
				}
				closeErr = <-waitDone
			}
		})
		return closeErr
	}

	// If the caller's start context is already cancelled, clean up immediately.
	if err := ctx.Err(); err != nil {
		_ = closeFn()
		return nil, err
	}

	return NewClientFromStreams(stdout, stdin, stderr, closeFn, handler), nil
}

// NewClientFromStreams constructs a Client over arbitrary stdio streams.
// This is useful both for process pipes and in-process mock LSP servers in tests.
func NewClientFromStreams(
	r io.Reader,
	w io.WriteCloser,
	stderr io.Reader,
	closeFn func() error,
	handler NotificationHandler,
) *Client {
	c := &Client{
		reader:       bufio.NewReaderSize(r, 64*1024),
		writer:       w,
		closer:       closeFn,
		pending:      make(map[int64]chan rpcResponse),
		notifHandler: handler,
		done:         make(chan struct{}),
		stderrDone:   make(chan struct{}),
	}

	if stderr != nil {
		go c.captureStderr(stderr)
	} else {
		close(c.stderrDone)
	}

	go c.readLoop()
	return c
}

// SetNotificationHandler replaces the notification callback in a thread-safe manner.
func (c *Client) SetNotificationHandler(handler NotificationHandler) {
	c.mu.Lock()
	c.notifHandler = handler
	c.mu.Unlock()
}

// Alive reports whether the client's read loop is still running.
func (c *Client) Alive() bool {
	select {
	case <-c.done:
		return false
	default:
		return true
	}
}

// Done returns a channel that is closed when the client's read loop exits.
func (c *Client) Done() <-chan struct{} {
	return c.done
}

// Err returns the terminal error that caused the client to stop, if any.
func (c *Client) Err() error {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.deadErr
}

// Stderr returns the captured tail of the language server's stderr output.
func (c *Client) Stderr() string {
	c.stderrMu.Lock()
	defer c.stderrMu.Unlock()
	return string(c.stderrBuf)
}

// Call sends a JSON-RPC request and waits for the matching response or context cancellation.
func (c *Client) Call(ctx context.Context, method string, params any, out any) error {
	if err := ctx.Err(); err != nil {
		return err
	}

	id := c.nextID.Add(1)
	respCh := make(chan rpcResponse, 1)

	c.mu.Lock()
	if c.closed {
		err := c.deadErr
		c.mu.Unlock()
		if err != nil {
			return fmt.Errorf("%w: %v", ErrClientClosed, err)
		}
		return ErrClientClosed
	}
	c.pending[id] = respCh
	c.mu.Unlock()

	rawParams, err := marshalOptional(params)
	if err != nil {
		c.removePending(id)
		return fmt.Errorf("marshal params for %s: %w", method, err)
	}

	idRaw, _ := json.Marshal(id)
	msg := rpcMessage{
		JSONRPC: "2.0",
		ID:      idRaw,
		Method:  method,
		Params:  rawParams,
	}
	if err := c.sendMessage(msg); err != nil {
		c.removePending(id)
		return fmt.Errorf("send %s: %w", method, err)
	}

	select {
	case resp := <-respCh:
		if resp.err != nil {
			return resp.err
		}
		if out != nil && len(resp.result) > 0 && string(bytes.TrimSpace(resp.result)) != "null" {
			if err := json.Unmarshal(resp.result, out); err != nil {
				return fmt.Errorf("unmarshal %s result: %w", method, err)
			}
		}
		return nil

	case <-ctx.Done():
		c.removePending(id)
		// Best-effort LSP request cancellation notification.
		_ = c.Notify("$/cancelRequest", map[string]any{"id": id})
		return ctx.Err()

	case <-c.done:
		c.removePending(id)
		if err := c.Err(); err != nil {
			return fmt.Errorf("%w: %v", ErrClientClosed, err)
		}
		return ErrClientClosed
	}
}

// Notify sends a JSON-RPC notification (no response expected).
func (c *Client) Notify(method string, params any) error {
	c.mu.Lock()
	closed := c.closed
	deadErr := c.deadErr
	c.mu.Unlock()
	if closed {
		if deadErr != nil {
			return fmt.Errorf("%w: %v", ErrClientClosed, deadErr)
		}
		return ErrClientClosed
	}

	rawParams, err := marshalOptional(params)
	if err != nil {
		return fmt.Errorf("marshal notification %s: %w", method, err)
	}

	msg := rpcMessage{
		JSONRPC: "2.0",
		Method:  method,
		Params:  rawParams,
	}
	return c.sendMessage(msg)
}

// Shutdown performs a clean LSP shutdown -> exit handshake and closes underlying resources.
func (c *Client) Shutdown(ctx context.Context) error {
	var shutdownErr error
	c.shutdownOnce.Do(func() {
		if ctx == nil {
			ctx = context.Background()
		}
		if _, hasDeadline := ctx.Deadline(); !hasDeadline {
			var cancel context.CancelFunc
			ctx, cancel = context.WithTimeout(ctx, defaultStopGrace)
			defer cancel()
		}

		if c.Alive() {
			_ = c.Call(ctx, "shutdown", nil, nil)
			_ = c.Notify("exit", nil)
		}

		c.markClosed(ErrClientClosed)

		if c.writer != nil {
			_ = c.writer.Close()
		}
		if c.closer != nil {
			shutdownErr = c.closer()
		}

		// Wait briefly for reader and stderr goroutines to drain.
		select {
		case <-c.done:
		case <-time.After(defaultStopGrace):
		}
		select {
		case <-c.stderrDone:
		case <-time.After(500 * time.Millisecond):
		}
	})
	return shutdownErr
}

func (c *Client) removePending(id int64) {
	c.mu.Lock()
	delete(c.pending, id)
	c.mu.Unlock()
}

func (c *Client) sendMessage(msg rpcMessage) error {
	payload, err := json.Marshal(msg)
	if err != nil {
		return err
	}
	c.writeMu.Lock()
	defer c.writeMu.Unlock()
	return writeFrame(c.writer, payload)
}

func (c *Client) readLoop() {
	defer close(c.done)

	for {
		payload, err := readFrame(c.reader)
		if err != nil {
			c.markClosed(err)
			return
		}

		var msg rpcMessage
		if err := json.Unmarshal(payload, &msg); err != nil {
			continue
		}

		hasID := len(msg.ID) > 0 && string(bytes.TrimSpace(msg.ID)) != "null"

		// Server-to-client request: respond asynchronously so readLoop never deadlocks
		// on bidirectional pipe writes while the server is still writing.
		if msg.Method != "" && hasID {
			go c.handleServerRequest(msg)
			continue
		}

		// Server-to-client notification.
		if msg.Method != "" && !hasID {
			c.mu.Lock()
			handler := c.notifHandler
			c.mu.Unlock()
			if handler != nil {
				handler(msg.Method, msg.Params)
			}
			continue
		}

		// Response to a client request.
		if hasID {
			id, err := parseNumericID(msg.ID)
			if err != nil {
				continue
			}
			c.mu.Lock()
			ch, ok := c.pending[id]
			if ok {
				delete(c.pending, id)
			}
			c.mu.Unlock()
			if ok {
				var respErr error
				if msg.Error != nil {
					respErr = msg.Error
				}
				ch <- rpcResponse{result: msg.Result, err: respErr}
			}
		}
	}
}

func (c *Client) handleServerRequest(msg rpcMessage) {
	var result any
	if msg.Method == "workspace/configuration" {
		// Reply with an array of nulls matching the number of requested items.
		var cfgParams struct {
			Items []json.RawMessage `json:"items"`
		}
		if err := json.Unmarshal(msg.Params, &cfgParams); err == nil {
			result = make([]any, len(cfgParams.Items))
		} else {
			result = []any{}
		}
	}
	rawResult, err := json.Marshal(result)
	if err != nil {
		rawResult = []byte("null")
	}
	resp := rpcMessage{
		JSONRPC: "2.0",
		ID:      msg.ID,
		Result:  rawResult,
	}
	_ = c.sendMessage(resp)
}

func (c *Client) markClosed(err error) {
	c.mu.Lock()
	if !c.closed {
		c.closed = true
		c.deadErr = err
	}
	pending := c.pending
	c.pending = make(map[int64]chan rpcResponse)
	c.mu.Unlock()

	failErr := ErrClientClosed
	if err != nil && !errors.Is(err, ErrClientClosed) {
		failErr = fmt.Errorf("%w: %v", ErrClientClosed, err)
	}
	for _, ch := range pending {
		ch <- rpcResponse{err: failErr}
	}
}

func (c *Client) captureStderr(r io.Reader) {
	defer close(c.stderrDone)
	buf := make([]byte, 4096)
	for {
		n, err := r.Read(buf)
		if n > 0 {
			c.stderrMu.Lock()
			c.stderrBuf = append(c.stderrBuf, buf[:n]...)
			if len(c.stderrBuf) > maxStderrBytes {
				c.stderrBuf = append([]byte(nil), c.stderrBuf[len(c.stderrBuf)-maxStderrBytes:]...)
			}
			c.stderrMu.Unlock()
		}
		if err != nil {
			return
		}
	}
}

func marshalOptional(v any) (json.RawMessage, error) {
	if v == nil {
		return nil, nil
	}
	b, err := json.Marshal(v)
	if err != nil {
		return nil, err
	}
	return json.RawMessage(b), nil
}

func parseNumericID(raw json.RawMessage) (int64, error) {
	var id int64
	if err := json.Unmarshal(raw, &id); err == nil {
		return id, nil
	}
	var s string
	if err := json.Unmarshal(raw, &s); err == nil {
		return strconv.ParseInt(s, 10, 64)
	}
	return 0, fmt.Errorf("unsupported json-rpc id %s", string(raw))
}

func writeFrame(w io.Writer, payload []byte) error {
	header := fmt.Sprintf("Content-Length: %d\r\n\r\n", len(payload))
	if _, err := io.WriteString(w, header); err != nil {
		return err
	}
	_, err := w.Write(payload)
	return err
}

func readFrame(r *bufio.Reader) ([]byte, error) {
	contentLength := -1
	for {
		line, err := r.ReadString('\n')
		if err != nil {
			return nil, err
		}
		trimmed := strings.TrimRight(line, "\r\n")
		if trimmed == "" {
			if contentLength < 0 {
				return nil, errors.New("lsp frame missing Content-Length header")
			}
			break
		}
		colon := strings.IndexByte(trimmed, ':')
		if colon < 0 {
			continue
		}
		key := strings.TrimSpace(trimmed[:colon])
		val := strings.TrimSpace(trimmed[colon+1:])
		if strings.EqualFold(key, "Content-Length") {
			n, err := strconv.Atoi(val)
			if err != nil || n < 0 {
				return nil, fmt.Errorf("invalid Content-Length %q", val)
			}
			if n > maxMessageBytes {
				return nil, fmt.Errorf("Content-Length %d exceeds limit %d", n, maxMessageBytes)
			}
			contentLength = n
		}
	}

	payload := make([]byte, contentLength)
	if _, err := io.ReadFull(r, payload); err != nil {
		return nil, err
	}
	return payload, nil
}
