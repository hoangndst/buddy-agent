package gateway

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strings"
	"time"
)

const defaultDiscordAPIBase = "https://discord.com/api/v10"

// DiscordAdapter is a pure-Go webhook/HTTP adapter for Discord REST messaging.
type DiscordAdapter struct {
	botToken   string
	apiBaseURL string
	httpClient *http.Client
}

// DiscordOption configures a DiscordAdapter.
type DiscordOption func(*DiscordAdapter)

// WithDiscordAPIBase overrides the Discord API base URL (useful for tests).
func WithDiscordAPIBase(baseURL string) DiscordOption {
	return func(a *DiscordAdapter) {
		if trimmed := strings.TrimRight(strings.TrimSpace(baseURL), "/"); trimmed != "" {
			a.apiBaseURL = trimmed
		}
	}
}

// WithDiscordHTTPClient overrides the HTTP client used for outbound API calls.
func WithDiscordHTTPClient(client *http.Client) DiscordOption {
	return func(a *DiscordAdapter) {
		if client != nil {
			a.httpClient = client
		}
	}
}

// NewDiscordAdapter constructs a DiscordAdapter.
func NewDiscordAdapter(botToken string, opts ...DiscordOption) *DiscordAdapter {
	a := &DiscordAdapter{
		botToken:   botToken,
		apiBaseURL: defaultDiscordAPIBase,
		httpClient: &http.Client{Timeout: 15 * time.Second},
	}
	for _, opt := range opts {
		if opt != nil {
			opt(a)
		}
	}
	return a
}

// Platform returns "discord".
func (a *DiscordAdapter) Platform() string { return "discord" }

type discordAuthor struct {
	ID  string `json:"id"`
	Bot bool   `json:"bot,omitempty"`
}

type discordMember struct {
	User *discordAuthor `json:"user,omitempty"`
}

type discordInteractionData struct {
	Options []struct {
		Name  string `json:"name"`
		Value any    `json:"value"`
	} `json:"options,omitempty"`
}

type discordPayload struct {
	ID        string                  `json:"id"`
	Type      int                     `json:"type,omitempty"`
	ChannelID string                  `json:"channel_id"`
	Content   string                  `json:"content,omitempty"`
	Author    *discordAuthor          `json:"author,omitempty"`
	Member    *discordMember          `json:"member,omitempty"`
	User      *discordAuthor          `json:"user,omitempty"`
	Data      *discordInteractionData `json:"data,omitempty"`
}

// ParseInbound decodes a Discord message or interaction webhook payload into InboundMessages.
func (a *DiscordAdapter) ParseInbound(r *http.Request) ([]InboundMessage, error) {
	body, err := readBoundedBody(r, MaxWebhookBodyBytes)
	if err != nil {
		return nil, err
	}
	if len(bytes.TrimSpace(body)) == 0 {
		return nil, errors.New("discord: empty webhook body")
	}

	var p discordPayload
	if err := json.Unmarshal(body, &p); err != nil {
		return nil, fmt.Errorf("discord: decode payload: %w", err)
	}

	sender := p.Author
	if sender == nil && p.Member != nil {
		sender = p.Member.User
	}
	if sender == nil {
		sender = p.User
	}
	if sender == nil || sender.Bot || strings.TrimSpace(sender.ID) == "" {
		return nil, nil
	}

	text := strings.TrimSpace(p.Content)
	if text == "" && p.Data != nil {
		for _, opt := range p.Data.Options {
			if s, ok := opt.Value.(string); ok && strings.TrimSpace(s) != "" {
				text = strings.TrimSpace(s)
				break
			}
		}
	}
	if text == "" {
		return nil, nil
	}

	return []InboundMessage{{
		Platform:  "discord",
		SenderID:  strings.TrimSpace(sender.ID),
		ChannelID: strings.TrimSpace(p.ChannelID),
		MessageID: strings.TrimSpace(p.ID),
		Text:      text,
	}}, nil
}

// Send posts a message to a Discord channel using the bot token.
func (a *DiscordAdapter) Send(ctx context.Context, msg OutboundMessage) error {
	if strings.TrimSpace(a.botToken) == "" {
		return errors.New("discord: bot token not configured")
	}
	if strings.TrimSpace(msg.ChannelID) == "" {
		return errors.New("discord: channel_id is required")
	}

	payload := map[string]any{
		"content": FormatReply("discord", msg.Text),
	}
	if ref := strings.TrimSpace(msg.ReplyToID); ref != "" {
		payload["message_reference"] = map[string]string{
			"message_id": ref,
		}
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	endpoint := fmt.Sprintf("%s/channels/%s/messages", a.apiBaseURL, strings.TrimSpace(msg.ChannelID))
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bot "+a.botToken)

	resp, err := a.httpClient.Do(req)
	if err != nil {
		return fmt.Errorf("discord: send message: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return fmt.Errorf("discord: create message returned HTTP %d", resp.StatusCode)
	}
	return nil
}
