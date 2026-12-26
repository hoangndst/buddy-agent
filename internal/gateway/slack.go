package gateway

import (
	"bytes"
	"context"
	"crypto/hmac"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const (
	defaultSlackAPIBase     = "https://slack.com/api"
	slackMaxSignatureSkew   = 5 * time.Minute
	slackSignatureVersion   = "v0"
	slackHeaderTimestamp    = "X-Slack-Request-Timestamp"
	slackHeaderSignature    = "X-Slack-Signature"
)

// VerifySlackSignature verifies a Slack Events API HMAC-SHA256 request signature
// and rejects timestamps outside a 5-minute replay window.
func VerifySlackSignature(signingSecret, timestamp, signature string, body []byte, now time.Time) bool {
	if signingSecret == "" || timestamp == "" || signature == "" {
		return false
	}
	ts, err := strconv.ParseInt(strings.TrimSpace(timestamp), 10, 64)
	if err != nil {
		return false
	}
	reqTime := time.Unix(ts, 0)
	skew := now.Sub(reqTime)
	if skew < 0 {
		skew = -skew
	}
	if skew > slackMaxSignatureSkew {
		return false
	}

	mac := hmac.New(sha256.New, []byte(signingSecret))
	mac.Write([]byte(slackSignatureVersion + ":" + timestamp + ":"))
	mac.Write(body)
	expected := slackSignatureVersion + "=" + hex.EncodeToString(mac.Sum(nil))

	if len(expected) != len(signature) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(expected), []byte(signature)) == 1
}

// SlackAdapter is a pure-Go webhook/HTTP adapter for the Slack Events API and chat.postMessage.
type SlackAdapter struct {
	botToken      string
	signingSecret string
	apiBaseURL    string
	httpClient    *http.Client
	now           func() time.Time
}

// SlackOption configures a SlackAdapter.
type SlackOption func(*SlackAdapter)

// WithSlackAPIBase overrides the Slack API base URL (useful for tests).
func WithSlackAPIBase(baseURL string) SlackOption {
	return func(a *SlackAdapter) {
		if trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/"); trimmed != "" {
			a.apiBaseURL = trimmed
		}
	}
}

// WithSlackHTTPClient overrides the HTTP client used for outbound API calls.
func WithSlackHTTPClient(client *http.Client) SlackOption {
	return func(a *SlackAdapter) {
		if client != nil {
			a.httpClient = client
		}
	}
}

// WithSlackClock overrides the clock used for replay-window validation (intended for tests).
func WithSlackClock(now func() time.Time) SlackOption {
	return func(a *SlackAdapter) {
		if now != nil {
			a.now = now
		}
	}
}

// NewSlackAdapter constructs a SlackAdapter.
func NewSlackAdapter(botToken, signingSecret string, opts ...SlackOption) *SlackAdapter {
	a := &SlackAdapter{
		botToken:      botToken,
		signingSecret: signingSecret,
		apiBaseURL:    defaultSlackAPIBase,
		httpClient:    &http.Client{Timeout: 15 * time.Second},
		now:           time.Now,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(a)
		}
	}
	return a
}

// Platform returns "slack".
func (a *SlackAdapter) Platform() string { return "slack" }

type slackEnvelope struct {
	Type  string      `json:"type"`
	Event *slackEvent `json:"event,omitempty"`
}

type slackEvent struct {
	Type    string `json:"type"`
	User    string `json:"user,omitempty"`
	BotID   string `json:"bot_id,omitempty"`
	Channel string `json:"channel,omitempty"`
	Text    string `json:"text,omitempty"`
	TS      string `json:"ts,omitempty"`
	Subtype string `json:"subtype,omitempty"`
}

// ParseInbound verifies the Slack request signature (when signingSecret is set)
// and decodes event_callback payloads into InboundMessages.
func (a *SlackAdapter) ParseInbound(r *http.Request) ([]InboundMessage, error) {
	body, err := readBoundedBody(r, MaxWebhookBodyBytes)
	if err != nil {
		return nil, err
	}
	if a.signingSecret != "" {
		ts := r.Header.Get(slackHeaderTimestamp)
		sig := r.Header.Get(slackHeaderSignature)
		if !VerifySlackSignature(a.signingSecret, ts, sig, body, a.now()) {
			return nil, ErrInvalidSignature
		}
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, errors.New("slack: empty webhook body")
	}

	var env slackEnvelope
	if err := json.Unmarshal(body, &env); err != nil {
		return nil, fmt.Errorf("slack: decode event: %w", err)
	}
	if env.Type != "event_callback" || env.Event == nil {
		return nil, nil
	}
	ev := env.Event
	if ev.BotID != "" || ev.Subtype == "bot_message" {
		return nil, nil
	}
	if ev.Type != "message" && ev.Type != "app_mention" {
		return nil, nil
	}
	text := strings.TrimSpace(ev.Text)
	if text == "" || strings.TrimSpace(ev.User) == "" {
		return nil, nil
	}

	return []InboundMessage{{
		Platform:  "slack",
		SenderID:  strings.TrimSpace(ev.User),
		ChannelID: strings.TrimSpace(ev.Channel),
		MessageID: strings.TrimSpace(ev.TS),
		Text:      text,
	}}, nil
}

// Send posts a message via Slack's chat.postMessage Web API method.
func (a *SlackAdapter) Send(ctx context.Context, msg OutboundMessage) error {
	if strings.TrimSpace(a.botToken) == "" {
		return errors.New("slack: bot token not configured")
	}
	if strings.TrimSpace(msg.ChannelID) == "" {
		return errors.New("slack: channel_id is required")
	}

	payload := map[string]any{
		"channel": msg.ChannelID,
		"text":    FormatReply("slack", msg.Text),
	}
	if threadTS := strings.TrimSpace(msg.ReplyToID); threadTS != "" {
		payload["thread_ts"] = threadTS
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	endpoint := fmt.Sprintf("%s/chat.postMessage", a.apiBaseURL)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+a.botToken)

	resp, err := a.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("slack: send message: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("slack: chat.postMessage returned HTTP %d", resp.StatusCode)
	}
	var slackResp struct {
		OK    *bool  `json:"ok,omitempty"`
		Error string `json:"error,omitempty"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&slackResp); err == nil && slackResp.OK != nil && !*slackResp.OK {
		return fmt.Errorf("slack: chat.postMessage error: %s", slackResp.Error)
	}
	return nil
}
