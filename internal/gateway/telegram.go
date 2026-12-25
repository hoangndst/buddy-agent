package gateway

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"
)

const defaultTelegramAPIBase = "https://api.telegram.org"

// TelegramAdapter is a pure-Go webhook/HTTP adapter for the Telegram Bot API.
type TelegramAdapter struct {
	botToken    string
	secretToken string
	apiBaseURL  string
	httpClient  *http.Client
}

// TelegramOption configures a TelegramAdapter.
type TelegramOption func(*TelegramAdapter)

// WithTelegramSecretToken enables X-Telegram-Bot-Api-Secret-Token header verification.
func WithTelegramSecretToken(secret string) TelegramOption {
	return func(a *TelegramAdapter) {
		a.secretToken = secret
	}
}

// WithTelegramAPIBase overrides the Telegram Bot API base URL (useful for tests).
func WithTelegramAPIBase(baseURL string) TelegramOption {
	return func(a *TelegramAdapter) {
		if trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/"); trimmed != "" {
			a.apiBaseURL = trimmed
		}
	}
}

// WithTelegramHTTPClient overrides the HTTP client used for outbound API calls.
func WithTelegramHTTPClient(client *http.Client) TelegramOption {
	return func(a *TelegramAdapter) {
		if client != nil {
			a.httpClient = client
		}
	}
}

// NewTelegramAdapter constructs a TelegramAdapter.
func NewTelegramAdapter(botToken string, opts ...TelegramOption) *TelegramAdapter {
	a := &TelegramAdapter{
		botToken:   botToken,
		apiBaseURL: defaultTelegramAPIBase,
		httpClient: &http.Client{Timeout: 15 * time.Second},
	}
	for _, opt := range opts {
		if opt != nil {
			opt(a)
		}
	}
	return a
}

// Platform returns "telegram".
func (a *TelegramAdapter) Platform() string { return "telegram" }

type telegramUpdate struct {
	UpdateID int64            `json:"update_id"`
	Message  *telegramMessage `json:"message,omitempty"`
}

type telegramMessage struct {
	MessageID int64         `json:"message_id"`
	From      *telegramUser `json:"from,omitempty"`
	Chat      telegramChat  `json:"chat"`
	Text      string        `json:"text"`
}

type telegramUser struct {
	ID    int64 `json:"id"`
	IsBot bool  `json:"is_bot,omitempty"`
}

type telegramChat struct {
	ID int64 `json:"id"`
}

// ParseInbound decodes a Telegram webhook Update payload into InboundMessages.
func (a *TelegramAdapter) ParseInbound(r *http.Request) ([]InboundMessage, error) {
	if a.secretToken != "" {
		got := r.Header.Get("X-Telegram-Bot-Api-Secret-Token")
		if len(got) != len(a.secretToken) ||
			subtle.ConstantTimeCompare([]byte(got), []byte(a.secretToken)) != 1 {
			return nil, ErrInvalidSignature
		}
	}

	body, err := readBoundedBody(r, MaxWebhookBodyBytes)
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, errors.New("telegram: empty webhook body")
	}

	var update telegramUpdate
	if err := json.Unmarshal(body, &update); err != nil {
		return nil, fmt.Errorf("telegram: decode update: %w", err)
	}
	if update.Message == nil || update.Message.From == nil || update.Message.From.IsBot {
		return nil, nil
	}
	text := strings.TrimSpace(update.Message.Text)
	if text == "" {
		return nil, nil
	}

	return []InboundMessage{{
		Platform:  "telegram",
		SenderID:  strconv.FormatInt(update.Message.From.ID, 10),
		ChannelID: strconv.FormatInt(update.Message.Chat.ID, 10),
		MessageID: strconv.FormatInt(update.Message.MessageID, 10),
		Text:      text,
	}}, nil
}

// Send delivers msg via the Telegram sendMessage Bot API method.
func (a *TelegramAdapter) Send(ctx context.Context, msg OutboundMessage) error {
	if strings.TrimSpace(a.botToken) == "" {
		return errors.New("telegram: bot token not configured")
	}
	payload := map[string]any{
		"chat_id": msg.ChannelID,
		"text":    FormatReply("telegram", msg.Text),
	}
	if id, err := strconv.ParseInt(strings.TrimSpace(msg.ReplyToID), 10, 64); err == nil && id > 0 {
		payload["reply_to_message_id"] = id
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	endpoint := fmt.Sprintf("%s/bot%s/sendMessage", a.apiBaseURL, a.botToken)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")

	resp, err := a.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("telegram: send message: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("telegram: sendMessage returned HTTP %d", resp.StatusCode)
	}
	return nil
}
