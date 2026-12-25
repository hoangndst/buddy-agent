package gateway

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"unicode/utf8"
)

const (
	// MaxWebhookBodyBytes caps inbound webhook payloads to 2 MiB.
	MaxWebhookBodyBytes = 2 << 20

	truncationSuffix = "\n… (truncated)"
)

// ErrInvalidSignature is returned by adapters when webhook signature verification fails.
var ErrInvalidSignature = errors.New("gateway: invalid webhook signature")

// InboundMessage represents a normalized message received from a messaging platform.
type InboundMessage struct {
	Platform  string            `json:"platform"`
	SenderID  string            `json:"sender_id"`
	ChannelID string            `json:"channel_id"`
	MessageID string            `json:"message_id,omitempty"`
	Text      string            `json:"text"`
	Metadata  map[string]string `json:"metadata,omitempty"`
}

// OutboundMessage represents a normalized reply or notification to send via an adapter.
type OutboundMessage struct {
	Platform  string `json:"platform"`
	ChannelID string `json:"channel_id"`
	ReplyToID string `json:"reply_to_id,omitempty"`
	Text      string `json:"text"`
}

// CronDigestEntry summarizes a single cron job execution for gateway digests.
type CronDigestEntry struct {
	JobID      string `json:"job_id"`
	Name       string `json:"name,omitempty"`
	Status     string `json:"status"`
	Summary    string `json:"summary,omitempty"`
	Error      string `json:"error,omitempty"`
	FinishedAt string `json:"finished_at,omitempty"`
}

// PromptRunner executes an approved inbound prompt and returns Buddy's text reply.
type PromptRunner func(ctx context.Context, msg InboundMessage) (string, error)

// Adapter bridges a messaging platform's HTTP webhook and outbound send API.
type Adapter interface {
	Platform() string
	ParseInbound(r *http.Request) ([]InboundMessage, error)
	Send(ctx context.Context, msg OutboundMessage) error
}

// Router gates inbound messages through PairingStore, routes approved messages to
// a PromptRunner, and delivers formatted replies and cron digests via adapters.
type Router struct {
	pairing  *PairingStore
	runner   PromptRunner
	mu       sync.RWMutex
	adapters map[string]Adapter
}

// NewRouter constructs a Router backed by pairing and runner.
func NewRouter(pairing *PairingStore, runner PromptRunner, adapters ...Adapter) *Router {
	r := &Router{
		pairing:  pairing,
		runner:   runner,
		adapters: make(map[string]Adapter, len(adapters)),
	}
	for _, a := range adapters {
		r.RegisterAdapter(a)
	}
	return r
}

// RegisterAdapter registers or replaces the adapter for its platform name.
func (r *Router) RegisterAdapter(a Adapter) {
	if a == nil {
		return
	}
	key := strings.ToLower(strings.TrimSpace(a.Platform()))
	if key == "" {
		return
	}
	r.mu.Lock()
	defer r.mu.Unlock()
	r.adapters[key] = a
}

// Adapter returns the registered adapter for platform, if present.
func (r *Router) Adapter(platform string) (Adapter, bool) {
	key := strings.ToLower(strings.TrimSpace(platform))
	r.mu.RLock()
	defer r.mu.RUnlock()
	a, ok := r.adapters[key]
	return a, ok
}

// HandleInbound enforces sender pairing and executes runner only for approved senders.
// It returns the outbound reply, whether the sender was approved, and any unexpected error.
func (r *Router) HandleInbound(ctx context.Context, msg InboundMessage) (OutboundMessage, bool, error) {
	platform, senderID := normalizePair(msg.Platform, msg.SenderID)
	msg.Platform = platform
	msg.SenderID = senderID

	if platform == "" || senderID == "" {
		return OutboundMessage{}, false, errors.New("gateway: inbound message missing platform or sender_id")
	}

	if r.pairing == nil {
		return OutboundMessage{}, false, errors.New("gateway: pairing store not configured")
	}

	if !r.pairing.IsApproved(platform, senderID) {
		code, err := r.pairing.IssueCode(platform, senderID)
		if err != nil {
			if errors.Is(err, ErrAlreadyApproved) {
				// Race between IsApproved and IssueCode; treat as approved below.
			} else {
				return OutboundMessage{}, false, err
			}
		} else {
			reply := fmt.Sprintf(
				"Pairing required. Ask your Buddy admin to approve code %s (expires in 10 minutes).",
				code,
			)
			return OutboundMessage{
				Platform:  platform,
				ChannelID: msg.ChannelID,
				ReplyToID: msg.MessageID,
				Text:      FormatReply(platform, reply),
			}, false, nil
		}
	}

	if r.runner == nil {
		return OutboundMessage{}, true, errors.New("gateway: prompt runner not configured")
	}

	reply, err := r.runner(ctx, msg)
	if err != nil {
		return OutboundMessage{
			Platform:  platform,
			ChannelID: msg.ChannelID,
			ReplyToID: msg.MessageID,
			Text:      FormatReply(platform, "Error: "+err.Error()),
		}, true, err
	}

	return OutboundMessage{
		Platform:  platform,
		ChannelID: msg.ChannelID,
		ReplyToID: msg.MessageID,
		Text:      FormatReply(platform, reply),
	}, true, nil
}

// Dispatch processes msg through HandleInbound and delivers the resulting message
// via the registered adapter for msg.Platform.
func (r *Router) Dispatch(ctx context.Context, msg InboundMessage) error {
	out, _, runErr := r.HandleInbound(ctx, msg)
	if out.Text != "" {
		adapter, ok := r.Adapter(out.Platform)
		if !ok {
			if runErr != nil {
				return runErr
			}
			return fmt.Errorf("gateway: no adapter registered for platform %q", out.Platform)
		}
		if sendErr := adapter.Send(ctx, out); sendErr != nil {
			if runErr != nil {
				return errors.Join(runErr, sendErr)
			}
			return sendErr
		}
	}
	return runErr
}

// SendCronDigest formats entries for platform and sends the digest to channelID.
func (r *Router) SendCronDigest(ctx context.Context, platform, channelID string, entries []CronDigestEntry) error {
	p := strings.ToLower(strings.TrimSpace(platform))
	adapter, ok := r.Adapter(p)
	if !ok {
		return fmt.Errorf("gateway: no adapter registered for platform %q", p)
	}
	return adapter.Send(ctx, OutboundMessage{
		Platform:  p,
		ChannelID: channelID,
		Text:      FormatCronDigest(p, entries),
	})
}

// WebhookHandler returns an http.Handler for inbound webhooks on the given platform.
func (r *Router) WebhookHandler(platform string) http.Handler {
	p := strings.ToLower(strings.TrimSpace(platform))
	return http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		if req.Method != http.MethodPost {
			w.Header().Set("Allow", http.MethodPost)
			writeJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method not allowed"})
			return
		}
		adapter, ok := r.Adapter(p)
		if !ok {
			writeJSON(w, http.StatusNotFound, map[string]any{"error": "unknown platform"})
			return
		}

		messages, err := adapter.ParseInbound(req)
		if err != nil {
			if errors.Is(err, ErrInvalidSignature) {
				writeJSON(w, http.StatusUnauthorized, map[string]any{"error": "invalid signature"})
				return
			}
			writeJSON(w, http.StatusBadRequest, map[string]any{"error": err.Error()})
			return
		}

		processed := 0
		for _, msg := range messages {
			if msg.Platform == "" {
				msg.Platform = p
			}
			if err := r.Dispatch(req.Context(), msg); err != nil {
				writeJSON(w, http.StatusInternalServerError, map[string]any{"error": err.Error()})
				return
			}
			processed++
		}

		writeJSON(w, http.StatusOK, map[string]any{
			"ok":        true,
			"processed": processed,
		})
	})
}

// FormatReply trims and bounds text to platform-appropriate message limits.
func FormatReply(platform, text string) string {
	cleaned := strings.TrimSpace(text)
	if cleaned == "" {
		return ""
	}
	limit := platformCharLimit(platform)
	if utf8.RuneCountInString(cleaned) <= limit {
		return cleaned
	}
	suffixRunes := utf8.RuneCountInString(truncationSuffix)
	keep := limit - suffixRunes
	if keep <= 0 {
		return truncateRunes(cleaned, limit)
	}
	return truncateRunes(cleaned, keep) + truncationSuffix
}

// FormatCronDigest formats cron execution outcomes into a concise message for platform.
func FormatCronDigest(platform string, entries []CronDigestEntry) string {
	if len(entries) == 0 {
		return "Cron Digest: no scheduled job runs recorded."
	}
	var b strings.Builder
	b.WriteString("Cron Digest\n")
	for _, entry := range entries {
		label := strings.TrimSpace(entry.Name)
		if label == "" {
			label = entry.JobID
		}
		status := strings.TrimSpace(entry.Status)
		if status == "" {
			status = "unknown"
		}
		fmt.Fprintf(&b, "- [%s] %s", status, label)
		if entry.FinishedAt != "" {
			fmt.Fprintf(&b, " (%s)", entry.FinishedAt)
		}
		if entry.Summary != "" {
			fmt.Fprintf(&b, ": %s", strings.TrimSpace(entry.Summary))
		}
		if entry.Error != "" {
			fmt.Fprintf(&b, " — error: %s", strings.TrimSpace(entry.Error))
		}
		b.WriteByte('\n')
	}
	return FormatReply(platform, b.String())
}

func platformCharLimit(platform string) int {
	switch strings.ToLower(strings.TrimSpace(platform)) {
	case "discord":
		return 2000
	case "telegram":
		return 4096
	case "slack":
		return 4000
	default:
		return 4000
	}
}

func truncateRunes(s string, maxRunes int) string {
	if maxRunes <= 0 {
		return ""
	}
	count := 0
	for i := range s {
		if count == maxRunes {
			return s[:i]
		}
		count++
	}
	return s
}

func readBoundedBody(r *http.Request, limit int64) ([]byte, error) {
	if r.Body == nil {
		return nil, nil
	}
	defer func() { _ = r.Body.Close() }()
	data, err := io.ReadAll(io.LimitReader(r.Body, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("request body exceeds %d bytes", limit)
	}
	return data, nil
}

func writeJSON(w http.ResponseWriter, status int, payload any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(payload)
}
