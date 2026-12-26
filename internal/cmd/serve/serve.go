// Package serve implements the `buddy serve` HTTP/REST/SSE server command.
package serve

import (
	"context"
	"crypto/rand"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/netip"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/hoangndst/buddy-agent/internal/client"
	"github.com/hoangndst/buddy-agent/internal/cmdutil"
	"github.com/hoangndst/buddy-agent/internal/daemon"
	"github.com/hoangndst/buddy-agent/internal/daemon/protocol"
	"github.com/hoangndst/buddy-agent/internal/gateway"
	"github.com/spf13/cobra"
)

const (
	// DefaultAddr is the default loopback listen address for `buddy serve`.
	DefaultAddr = "127.0.0.1:7337"
	// MaxRequestBodyBytes bounds inbound JSON request bodies to 2 MiB.
	MaxRequestBodyBytes = 2 << 20
	// DefaultReadHeaderTimeout protects the server against slowloris headers.
	DefaultReadHeaderTimeout = 10 * time.Second
	// tokenBytes is the entropy size for auto-generated bearer tokens (32 bytes -> 64 hex chars).
	tokenBytes = 32
)

// ConversationItem is the REST representation of a Buddy conversation.
type ConversationItem struct {
	ID        string `json:"id"`
	Title     string `json:"title,omitempty"`
	Task      string `json:"task,omitempty"`
	State     string `json:"state,omitempty"`
	CreatedAt string `json:"created_at,omitempty"`
	UpdatedAt string `json:"updated_at,omitempty"`
}

// CreateConversationRequest is the payload for POST /v1/conversations.
type CreateConversationRequest struct {
	Prompt  string `json:"prompt"`
	WorkDir string `json:"work_dir,omitempty"`
	Model   string `json:"model,omitempty"`
}

// SubmitMessageRequest is the payload for POST /v1/conversations/{id}/messages.
type SubmitMessageRequest struct {
	Prompt       string `json:"prompt"`
	SubmissionID string `json:"submission_id,omitempty"`
	Mode         string `json:"mode,omitempty"`
}

// SSEEvent represents a single Server-Sent Event frame emitted during message streaming.
type SSEEvent struct {
	ID    uint64 `json:"id,omitempty"`
	Event string `json:"event,omitempty"`
	Data  any    `json:"data"`
}

// ServeBackend abstracts the daemon/runtime operations exposed by the HTTP server.
type ServeBackend interface {
	ListConversations(ctx context.Context, workDir string, limit int) ([]ConversationItem, error)
	StartConversation(ctx context.Context, req CreateConversationRequest) (ConversationItem, error)
	SubmitMessageStream(ctx context.Context, conversationID string, req SubmitMessageRequest, emit func(SSEEvent) error) error
	CronStatus(ctx context.Context) (*protocol.CronStatusResult, error)
}

// NewServeCmd constructs the `buddy serve` Cobra command.
func NewServeCmd(f *cmdutil.Factory) *cobra.Command {
	var (
		addr       string
		token      string
		socketPath string
	)

	cmd := &cobra.Command{
		Use:   "serve",
		Short: "Serve Buddy HTTP/REST/SSE API",
		Long:  "Start an authenticated HTTP/REST/SSE server exposing Buddy conversations and daemon cron status.",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			resolvedToken, generated, err := ResolveAuthToken(addr, token)
			if err != nil {
				return err
			}
			if generated {
				_, _ = fmt.Fprintf(f.IOStreams.Out, "Generated bearer token: %s\n", resolvedToken)
			}

			if socketPath == "" {
				socketPath = daemon.GetDefaultSocketPath()
			}
			cl, err := client.Connect(socketPath)
			if err != nil {
				return fmt.Errorf("connect to daemon socket %s: %w", socketPath, err)
			}
			defer func() { _ = cl.Close() }()

			workDir := ""
			if f.WorkDir != nil {
				if wd, err := f.WorkDir(); err == nil {
					workDir = wd
				}
			}

			backend := &daemonBackend{
				client:  cl,
				workDir: workDir,
				policy:  f.Policy,
			}

			home := ""
			if f.UserHome != nil {
				home, _ = f.UserHome()
			}
			if home == "" {
				home, _ = os.UserHomeDir()
			}
			pairingPath := filepath.Join(home, ".buddy", "gateway-pairing.json")
			gatewayRouter, err := NewGatewayRouterFromEnv(backend, pairingPath)
			if err != nil {
				return fmt.Errorf("configure messaging gateway: %w", err)
			}

			srv := &http.Server{
				Addr:              addr,
				Handler:           NewHandlerWithGateway(backend, resolvedToken, gatewayRouter),
				ReadHeaderTimeout: DefaultReadHeaderTimeout,
			}

			_, _ = fmt.Fprintf(f.IOStreams.Out, "Serving Buddy API on http://%s\n", addr)
			return RunServer(cmd.Context(), srv)
		},
	}

	cmd.Flags().StringVar(&addr, "addr", DefaultAddr, "Address to bind the HTTP server")
	cmd.Flags().StringVar(&token, "token", "", "Bearer token for API authentication (required for non-loopback --addr)")
	cmd.Flags().StringVar(&socketPath, "socket", "", "Path to the Buddy daemon Unix domain socket")
	return cmd
}

// ResolveAuthToken validates non-loopback binding safety and auto-generates a
// 32-byte random hex token when token is omitted on a loopback address.
func ResolveAuthToken(addr, token string) (resolved string, generated bool, err error) {
	trimmed := strings.TrimSpace(token)
	if trimmed != "" {
		return trimmed, false, nil
	}
	if !IsLoopbackAddr(addr) {
		return "", false, fmt.Errorf("refusing to bind non-loopback address %q without explicit --token", addr)
	}
	generatedToken, err := GenerateToken()
	if err != nil {
		return "", false, err
	}
	return generatedToken, true, nil
}

// GenerateToken returns a cryptographically random 32-byte hex-encoded token.
func GenerateToken() (string, error) {
	buf := make([]byte, tokenBytes)
	if _, err := rand.Read(buf); err != nil {
		return "", fmt.Errorf("generate bearer token: %w", err)
	}
	return hex.EncodeToString(buf), nil
}

// IsLoopbackAddr reports whether addr targets a loopback host (localhost, 127.0.0.0/8, ::1).
func IsLoopbackAddr(addr string) bool {
	host, _, err := net.SplitHostPort(strings.TrimSpace(addr))
	if err != nil {
		return false
	}
	host = strings.TrimSpace(strings.Trim(host, "[]"))
	if strings.EqualFold(host, "localhost") {
		return true
	}
	ip, err := netip.ParseAddr(host)
	if err != nil {
		return false
	}
	return ip.IsLoopback()
}

// RunServer starts srv and shuts it down gracefully when ctx is canceled.
func RunServer(ctx context.Context, srv *http.Server) error {
	ln, err := net.Listen("tcp", srv.Addr)
	if err != nil {
		return err
	}
	errCh := make(chan error, 1)
	go func() {
		errCh <- srv.Serve(ln)
	}()

	select {
	case <-ctx.Done():
		shutdownCtx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutdownCtx)
		err := <-errCh
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	case err := <-errCh:
		if errors.Is(err, http.ErrServerClosed) {
			return nil
		}
		return err
	}
}

// NewGatewayRouterFromEnv builds a gateway.Router when any platform webhook
// environment credentials are configured. It returns (nil, nil) if none are set.
func NewGatewayRouterFromEnv(backend ServeBackend, pairingPath string) (*gateway.Router, error) {
	var adapters []gateway.Adapter

	if tok := strings.TrimSpace(os.Getenv("BUDDY_TELEGRAM_BOT_TOKEN")); tok != "" {
		var opts []gateway.TelegramOption
		if secret := strings.TrimSpace(os.Getenv("BUDDY_TELEGRAM_SECRET_TOKEN")); secret != "" {
			opts = append(opts, gateway.WithTelegramSecretToken(secret))
		}
		adapters = append(adapters, gateway.NewTelegramAdapter(tok, opts...))
	}
	if tok := strings.TrimSpace(os.Getenv("BUDDY_DISCORD_BOT_TOKEN")); tok != "" {
		adapters = append(adapters, gateway.NewDiscordAdapter(tok))
	}
	if tok := strings.TrimSpace(os.Getenv("BUDDY_SLACK_BOT_TOKEN")); tok != "" {
		if secret := strings.TrimSpace(os.Getenv("BUDDY_SLACK_SIGNING_SECRET")); secret != "" {
			adapters = append(adapters, gateway.NewSlackAdapter(tok, secret))
		}
	}

	if len(adapters) == 0 {
		return nil, nil
	}
	store, err := gateway.NewPairingStore(pairingPath)
	if err != nil {
		return nil, err
	}
	return gateway.NewRouter(store, NewGatewayPromptRunner(backend), adapters...), nil
}

// NewGatewayPromptRunner adapts ServeBackend into a gateway.PromptRunner that
// starts a conversation per platform/channel and submits subsequent messages to it.
func NewGatewayPromptRunner(backend ServeBackend) gateway.PromptRunner {
	var mu sync.Mutex
	channelConvs := make(map[string]string)

	return func(ctx context.Context, msg gateway.InboundMessage) (string, error) {
		if backend == nil {
			return "", errors.New("serve backend unavailable")
		}
		key := msg.Platform + ":" + msg.ChannelID
		mu.Lock()
		convID := channelConvs[key]
		mu.Unlock()

		if convID == "" {
			item, err := backend.StartConversation(ctx, CreateConversationRequest{Prompt: msg.Text})
			if err != nil {
				return "", err
			}
			mu.Lock()
			channelConvs[key] = item.ID
			mu.Unlock()
			return fmt.Sprintf("Started conversation %s.", item.ID), nil
		}

		var reply strings.Builder
		err := backend.SubmitMessageStream(ctx, convID, SubmitMessageRequest{Prompt: msg.Text}, func(ev SSEEvent) error {
			switch ev.Event {
			case "text_delta":
				if m, ok := ev.Data.(map[string]string); ok {
					reply.WriteString(m["delta"])
				} else if m, ok := ev.Data.(map[string]any); ok {
					if d, ok := m["delta"].(string); ok {
						reply.WriteString(d)
					}
				}
			case "text_complete":
				if m, ok := ev.Data.(map[string]string); ok && m["text"] != "" {
					reply.Reset()
					reply.WriteString(m["text"])
				} else if m, ok := ev.Data.(map[string]any); ok {
					if t, ok := m["text"].(string); ok && t != "" {
						reply.Reset()
						reply.WriteString(t)
					}
				}
			}
			return nil
		})
		if err != nil {
			return "", err
		}
		if text := strings.TrimSpace(reply.String()); text != "" {
			return text, nil
		}
		return fmt.Sprintf("Submitted message to conversation %s.", convID), nil
	}
}

// NewHandler constructs the HTTP handler for `buddy serve`.
// All /v1/* routes enforce constant-time Bearer token authentication.
func NewHandler(backend ServeBackend, token string) http.Handler {
	return NewHandlerWithGateway(backend, token, nil)
}

// NewHandlerWithGateway constructs the HTTP handler for `buddy serve` and, when
// gatewayRouter is non-nil, mounts /webhooks/telegram, /webhooks/discord, and
// /webhooks/slack for verified inbound messaging webhooks.
func NewHandlerWithGateway(backend ServeBackend, token string, gatewayRouter *gateway.Router) http.Handler {
	mux := http.NewServeMux()

	mux.HandleFunc("GET /health", func(w http.ResponseWriter, _ *http.Request) {
		writeJSON(w, http.StatusOK, map[string]string{"status": "ok"})
	})

	requireAuth := func(next http.HandlerFunc) http.HandlerFunc {
		return func(w http.ResponseWriter, r *http.Request) {
			if !authorizeBearer(r.Header.Get("Authorization"), token) {
				w.Header().Set("WWW-Authenticate", "Bearer")
				writeJSON(w, http.StatusUnauthorized, map[string]string{"error": "unauthorized"})
				return
			}
			if backend == nil {
				writeJSON(w, http.StatusServiceUnavailable, map[string]string{"error": "backend unavailable"})
				return
			}
			next(w, r)
		}
	}

	mux.HandleFunc("GET /v1/conversations", requireAuth(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		workDir := strings.TrimSpace(q.Get("work_dir"))
		limit := 50
		if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
			n, err := strconv.Atoi(raw)
			if err != nil || n < 0 {
				writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid limit"})
				return
			}
			limit = n
		}
		items, err := backend.ListConversations(r.Context(), workDir, limit)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		if items == nil {
			items = []ConversationItem{}
		}
		writeJSON(w, http.StatusOK, map[string]any{"conversations": items})
	}))

	mux.HandleFunc("POST /v1/conversations", requireAuth(func(w http.ResponseWriter, r *http.Request) {
		var req CreateConversationRequest
		if !readJSONBody(w, r, &req) {
			return
		}
		if strings.TrimSpace(req.Prompt) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "prompt is required"})
			return
		}
		item, err := backend.StartConversation(r.Context(), req)
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		writeJSON(w, http.StatusCreated, item)
	}))

	mux.HandleFunc("POST /v1/conversations/{id}/messages", requireAuth(func(w http.ResponseWriter, r *http.Request) {
		id := strings.TrimSpace(r.PathValue("id"))
		if id == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "conversation id is required"})
			return
		}
		var req SubmitMessageRequest
		if !readJSONBody(w, r, &req) {
			return
		}
		if strings.TrimSpace(req.Prompt) == "" {
			writeJSON(w, http.StatusBadRequest, map[string]string{"error": "prompt is required"})
			return
		}

		flusher, ok := w.(http.Flusher)
		if !ok {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": "streaming unsupported"})
			return
		}

		w.Header().Set("Content-Type", "text/event-stream")
		w.Header().Set("Cache-Control", "no-cache")
		w.Header().Set("Connection", "keep-alive")
		w.Header().Set("X-Accel-Buffering", "no")
		w.WriteHeader(http.StatusOK)
		flusher.Flush()

		emit := func(ev SSEEvent) error {
			dataBytes, err := json.Marshal(ev.Data)
			if err != nil {
				return err
			}
			if ev.ID > 0 {
				if _, err := fmt.Fprintf(w, "id: %d\n", ev.ID); err != nil {
					return err
				}
			}
			if ev.Event != "" {
				if _, err := fmt.Fprintf(w, "event: %s\n", ev.Event); err != nil {
					return err
				}
			}
			if _, err := fmt.Fprintf(w, "data: %s\n\n", dataBytes); err != nil {
				return err
			}
			flusher.Flush()
			return nil
		}

		if err := backend.SubmitMessageStream(r.Context(), id, req, emit); err != nil {
			_ = emit(SSEEvent{
				Event: "error",
				Data:  map[string]string{"error": err.Error()},
			})
		}
	}))

	mux.HandleFunc("GET /v1/cron/status", requireAuth(func(w http.ResponseWriter, r *http.Request) {
		status, err := backend.CronStatus(r.Context())
		if err != nil {
			writeJSON(w, http.StatusInternalServerError, map[string]string{"error": err.Error()})
			return
		}
		if status == nil {
			status = &protocol.CronStatusResult{Jobs: []protocol.CronJobStatusEntry{}}
		}
		writeJSON(w, http.StatusOK, status)
	}))

	if gatewayRouter != nil {
		mux.Handle("/webhooks/telegram", gatewayRouter.WebhookHandler("telegram"))
		mux.Handle("/webhooks/discord", gatewayRouter.WebhookHandler("discord"))
		mux.Handle("/webhooks/slack", gatewayRouter.WebhookHandler("slack"))
	}

	return mux
}

func authorizeBearer(authHeader, expectedToken string) bool {
	if expectedToken == "" {
		return false
	}
	scheme, value, ok := strings.Cut(strings.TrimSpace(authHeader), " ")
	if !ok || !strings.EqualFold(scheme, "Bearer") {
		return false
	}
	got := strings.TrimSpace(value)
	if len(got) != len(expectedToken) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(got), []byte(expectedToken)) == 1
}

func readJSONBody(w http.ResponseWriter, r *http.Request, dst any) bool {
	if r.Body == nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "empty request body"})
		return false
	}
	defer func() { _ = r.Body.Close() }()

	data, err := io.ReadAll(io.LimitReader(r.Body, MaxRequestBodyBytes+1))
	if err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "failed to read request body"})
		return false
	}
	if int64(len(data)) > MaxRequestBodyBytes {
		writeJSON(w, http.StatusRequestEntityTooLarge, map[string]string{"error": "request body exceeds 2 MiB limit"})
		return false
	}
	if err := json.Unmarshal(data, dst); err != nil {
		writeJSON(w, http.StatusBadRequest, map[string]string{"error": "invalid JSON body"})
		return false
	}
	return true
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
