package provider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/hoangndst/buddy-agent/internal/tools"
	"github.com/openai/openai-go"
)

const (
	// DefaultAnthropicBaseURL is the default Anthropic API base URL.
	DefaultAnthropicBaseURL = "https://api.anthropic.com"
	// DefaultAnthropicVersion is the default Anthropic API version header.
	DefaultAnthropicVersion = "2023-06-01"
	// DefaultAnthropicMaxTokens is used when GenerateRequest.MaxTokens is unset.
	DefaultAnthropicMaxTokens = 8192
	// DefaultCacheKeepaliveInterval is the recommended idle ping interval for Anthropic prompt caches (~5m TTL).
	DefaultCacheKeepaliveInterval = 4 * time.Minute
)

// StartCacheKeepalive starts an optional background goroutine that invokes pingFn
// every interval while ctx is active to keep Anthropic ephemeral prompt caches warm.
// It is gated on BUDDY_CACHE_KEEPALIVE=true and returns a stop function safe to call multiple times.
func StartCacheKeepalive(ctx context.Context, interval time.Duration, pingFn func(context.Context) error) func() {
	if !strings.EqualFold(strings.TrimSpace(os.Getenv("BUDDY_CACHE_KEEPALIVE")), "true") {
		return func() {}
	}
	if pingFn == nil || interval <= 0 {
		return func() {}
	}
	if ctx == nil {
		ctx = context.Background()
	}
	keepaliveCtx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		ticker := time.NewTicker(interval)
		defer ticker.Stop()
		for {
			select {
			case <-keepaliveCtx.Done():
				return
			case <-ticker.C:
				_ = pingFn(keepaliveCtx)
			}
		}
	}()
	var once sync.Once
	return func() {
		once.Do(func() {
			cancel()
			<-done
		})
	}
}

// AnthropicConfig configures AnthropicProvider.
type AnthropicConfig struct {
	BaseURL    string
	APIKey     string
	Version    string
	HTTPClient *http.Client
}

// AnthropicProvider implements ModelProvider and StreamModelProvider for the
// native Anthropic Messages API (/v1/messages) with prompt caching and thinking blocks.
type AnthropicProvider struct {
	baseURL    string
	apiKey     string
	version    string
	httpClient *http.Client
}

// NewAnthropicProvider initializes an AnthropicProvider.
func NewAnthropicProvider(cfg AnthropicConfig) *AnthropicProvider {
	baseURL := strings.TrimSpace(cfg.BaseURL)
	if baseURL == "" {
		baseURL = DefaultAnthropicBaseURL
	}
	version := strings.TrimSpace(cfg.Version)
	if version == "" {
		version = DefaultAnthropicVersion
	}
	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	return &AnthropicProvider{
		baseURL:    strings.TrimRight(baseURL, "/"),
		apiKey:     cfg.APIKey,
		version:    version,
		httpClient: httpClient,
	}
}

// Protocol returns "anthropic".
func (p *AnthropicProvider) Protocol() string {
	return "anthropic"
}

type anthropicCacheControl struct {
	Type string `json:"type"`
}

type anthropicSystemBlock struct {
	Type         string                 `json:"type"`
	Text         string                 `json:"text"`
	CacheControl *anthropicCacheControl `json:"cache_control,omitempty"`
}

type anthropicTool struct {
	Name         string                 `json:"name"`
	Description  string                 `json:"description,omitempty"`
	InputSchema  any                    `json:"input_schema"`
	CacheControl *anthropicCacheControl `json:"cache_control,omitempty"`
}

type anthropicImageSource struct {
	Type      string `json:"type"`
	MediaType string `json:"media_type"`
	Data      string `json:"data"`
}

type anthropicContentBlock struct {
	Type         string                 `json:"type"`
	Text         string                 `json:"text,omitempty"`
	Thinking     string                 `json:"thinking,omitempty"`
	Signature    string                 `json:"signature,omitempty"`
	Source       *anthropicImageSource  `json:"source,omitempty"`
	ID           string                 `json:"id,omitempty"`
	Name         string                 `json:"name,omitempty"`
	Input        json.RawMessage        `json:"input,omitempty"`
	ToolUseID    string                 `json:"tool_use_id,omitempty"`
	Content      string                 `json:"content,omitempty"`
	CacheControl *anthropicCacheControl `json:"cache_control,omitempty"`
}

type anthropicMessage struct {
	Role    string                  `json:"role"`
	Content []anthropicContentBlock `json:"content"`
}

type anthropicThinkingConfig struct {
	Type         string `json:"type"`
	BudgetTokens int    `json:"budget_tokens"`
}

type anthropicRequest struct {
	Model     string                   `json:"model"`
	MaxTokens int                      `json:"max_tokens"`
	System    []anthropicSystemBlock   `json:"system,omitempty"`
	Tools     []anthropicTool          `json:"tools,omitempty"`
	Messages  []anthropicMessage       `json:"messages"`
	Stream    bool                     `json:"stream,omitempty"`
	Thinking  *anthropicThinkingConfig `json:"thinking,omitempty"`
}

type anthropicUsage struct {
	InputTokens              int64 `json:"input_tokens"`
	OutputTokens             int64 `json:"output_tokens"`
	CacheCreationInputTokens int64 `json:"cache_creation_input_tokens"`
	CacheReadInputTokens     int64 `json:"cache_read_input_tokens"`
}

type anthropicResponse struct {
	ID         string                  `json:"id"`
	Type       string                  `json:"type"`
	Role       string                  `json:"role"`
	Content    []anthropicContentBlock `json:"content"`
	StopReason string                  `json:"stop_reason"`
	Usage      anthropicUsage          `json:"usage"`
}

type anthropicErrorEnvelope struct {
	Type  string `json:"type"`
	Error struct {
		Type    string `json:"type"`
		Message string `json:"message"`
	} `json:"error"`
}

func (p *AnthropicProvider) endpointURL() string {
	if strings.HasSuffix(p.baseURL, "/v1") {
		return p.baseURL + "/messages"
	}
	return p.baseURL + "/v1/messages"
}

func (p *AnthropicProvider) buildRequest(req GenerateRequest, stream bool) anthropicRequest {
	maxTokens := req.MaxTokens
	if maxTokens <= 0 {
		maxTokens = DefaultAnthropicMaxTokens
	}

	var thinking *anthropicThinkingConfig
	switch strings.ToLower(strings.TrimSpace(req.ReasoningEffort)) {
	case "low":
		thinking = &anthropicThinkingConfig{Type: "enabled", BudgetTokens: 2048}
	case "medium":
		thinking = &anthropicThinkingConfig{Type: "enabled", BudgetTokens: 4096}
	case "high":
		thinking = &anthropicThinkingConfig{Type: "enabled", BudgetTokens: 8192}
	}
	if thinking != nil && maxTokens <= thinking.BudgetTokens {
		maxTokens = thinking.BudgetTokens + 4096
	}

	systemBlocks, messages := mapMessagesToAnthropicWithThinking(attachImagesToLastUserMessage(req.Messages, req.PendingImages), req.ThinkingBlocksByToolCall)

	// Apply ephemeral prompt caching to the system boundary.
	if len(systemBlocks) > 0 {
		systemBlocks[len(systemBlocks)-1].CacheControl = &anthropicCacheControl{Type: "ephemeral"}
	}

	// Convert tools and apply ephemeral prompt caching to the last tool definition.
	var anthropicTools []anthropicTool
	if len(req.Tools) > 0 {
		anthropicTools = make([]anthropicTool, 0, len(req.Tools))
		for _, t := range req.Tools {
			anthropicTools = append(anthropicTools, anthropicTool{
				Name:        t.Name(),
				Description: t.Description(),
				InputSchema: tools.CanonicalizeParameters(t.Parameters()),
			})
		}
		anthropicTools[len(anthropicTools)-1].CacheControl = &anthropicCacheControl{Type: "ephemeral"}
	}

	// Apply ephemeral prompt caching to the latest history boundary (last block of last user message).
	for i := len(messages) - 1; i >= 0; i-- {
		if messages[i].Role == "user" && len(messages[i].Content) > 0 {
			messages[i].Content[len(messages[i].Content)-1].CacheControl = &anthropicCacheControl{Type: "ephemeral"}
			break
		}
	}

	return anthropicRequest{
		Model:     req.Model,
		MaxTokens: maxTokens,
		System:    systemBlocks,
		Tools:     anthropicTools,
		Messages:  messages,
		Stream:    stream,
		Thinking:  thinking,
	}
}

func mapMessagesToAnthropic(msgs []openai.ChatCompletionMessageParamUnion) ([]anthropicSystemBlock, []anthropicMessage) {
	return mapMessagesToAnthropicWithThinking(msgs, nil)
}

func mapMessagesToAnthropicWithThinking(msgs []openai.ChatCompletionMessageParamUnion, thinkingByToolCall map[string][]ThinkingBlock) ([]anthropicSystemBlock, []anthropicMessage) {
	var systemBlocks []anthropicSystemBlock
	var out []anthropicMessage

	appendMsg := func(role string, blocks ...anthropicContentBlock) {
		if len(blocks) == 0 {
			return
		}
		if len(out) > 0 && out[len(out)-1].Role == role {
			out[len(out)-1].Content = append(out[len(out)-1].Content, blocks...)
			return
		}
		out = append(out, anthropicMessage{
			Role:    role,
			Content: blocks,
		})
	}

	for _, msg := range msgs {
		if msg.OfSystem != nil {
			if msg.OfSystem.Content.OfString.Valid() && msg.OfSystem.Content.OfString.Value != "" {
				systemBlocks = append(systemBlocks, anthropicSystemBlock{
					Type: "text",
					Text: msg.OfSystem.Content.OfString.Value,
				})
			}
			continue
		}
		if msg.OfDeveloper != nil {
			if msg.OfDeveloper.Content.OfString.Valid() && msg.OfDeveloper.Content.OfString.Value != "" {
				systemBlocks = append(systemBlocks, anthropicSystemBlock{
					Type: "text",
					Text: msg.OfDeveloper.Content.OfString.Value,
				})
			}
			continue
		}
		if msg.OfUser != nil {
			if msg.OfUser.Content.OfString.Valid() {
				appendMsg("user", anthropicContentBlock{
					Type: "text",
					Text: msg.OfUser.Content.OfString.Value,
				})
			} else if len(msg.OfUser.Content.OfArrayOfContentParts) > 0 {
				var blocks []anthropicContentBlock
				for _, part := range msg.OfUser.Content.OfArrayOfContentParts {
					if part.OfText != nil {
						blocks = append(blocks, anthropicContentBlock{
							Type: "text",
							Text: part.OfText.Text,
						})
					} else if part.OfImageURL != nil {
						if img, ok := parseImageDataURI(part.OfImageURL.ImageURL.URL); ok {
							blocks = append(blocks, anthropicContentBlock{
								Type: "image",
								Source: &anthropicImageSource{
									Type:      "base64",
									MediaType: img.MIMEType,
									Data:      img.Base64Data,
								},
							})
						}
					}
				}
				appendMsg("user", blocks...)
			}
			continue
		}
		if msg.OfAssistant != nil {
			var blocks []anthropicContentBlock
			if len(thinkingByToolCall) > 0 && len(msg.OfAssistant.ToolCalls) > 0 {
				for _, tc := range msg.OfAssistant.ToolCalls {
					if tbs, ok := thinkingByToolCall[tc.ID]; ok && len(tbs) > 0 {
						for _, tb := range tbs {
							if tb.Signature != "" || tb.Thinking != "" {
								blocks = append(blocks, anthropicContentBlock{
									Type:      "thinking",
									Thinking:  tb.Thinking,
									Signature: tb.Signature,
								})
							}
						}
						break
					}
				}
			}
			if msg.OfAssistant.Content.OfString.Valid() && msg.OfAssistant.Content.OfString.Value != "" {
				blocks = append(blocks, anthropicContentBlock{
					Type: "text",
					Text: msg.OfAssistant.Content.OfString.Value,
				})
			}
			for _, tc := range msg.OfAssistant.ToolCalls {
				rawInput := strings.TrimSpace(tc.Function.Arguments)
				if rawInput == "" || !json.Valid([]byte(rawInput)) {
					rawInput = "{}"
				}
				blocks = append(blocks, anthropicContentBlock{
					Type:  "tool_use",
					ID:    tc.ID,
					Name:  tc.Function.Name,
					Input: json.RawMessage(rawInput),
				})
			}
			appendMsg("assistant", blocks...)
			continue
		}
		if msg.OfTool != nil {
			content := ""
			if msg.OfTool.Content.OfString.Valid() {
				content = msg.OfTool.Content.OfString.Value
			}
			appendMsg("user", anthropicContentBlock{
				Type:      "tool_result",
				ToolUseID: msg.OfTool.ToolCallID,
				Content:   content,
			})
			continue
		}
	}

	return systemBlocks, out
}

func (p *AnthropicProvider) doRequest(ctx context.Context, payload anthropicRequest, acceptSSE bool) (*http.Response, error) {
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal anthropic request: %w", err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpointURL(), bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("create anthropic request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	httpReq.Header.Set("anthropic-version", p.version)
	if p.apiKey != "" {
		httpReq.Header.Set("x-api-key", p.apiKey)
	}
	if acceptSSE {
		httpReq.Header.Set("Accept", "text/event-stream")
	}

	resp, err := p.httpClient.Do(httpReq)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer func() { _ = resp.Body.Close() }()
		return nil, parseAnthropicHTTPError(resp)
	}
	return resp, nil
}

func parseAnthropicHTTPError(resp *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	var env anthropicErrorEnvelope
	msg := ""
	if json.Unmarshal(raw, &env) == nil && env.Error.Message != "" {
		if env.Error.Type != "" {
			msg = env.Error.Type + ": " + env.Error.Message
		} else {
			msg = env.Error.Message
		}
	}
	return &HTTPStatusError{
		Provider:   "anthropic",
		StatusCode: resp.StatusCode,
		Message:    msg,
		Body:       strings.TrimSpace(string(raw)),
		RetryAfter: ParseRetryAfter(resp.Header.Get("Retry-After")),
	}
}

// Generate executes a non-streaming Anthropic Messages API request.
func (p *AnthropicProvider) Generate(ctx context.Context, req GenerateRequest) (*GenerateResponse, error) {
	payload := p.buildRequest(req, false)
	resp, err := p.doRequest(ctx, payload, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	var parsed anthropicResponse
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, fmt.Errorf("decode anthropic response: %w", err)
	}

	var textParts []string
	var thinkingParts []string
	var thinkingBlocks []ThinkingBlock
	var toolCalls []ToolCall

	for i, blk := range parsed.Content {
		switch blk.Type {
		case "text":
			if blk.Text != "" {
				textParts = append(textParts, blk.Text)
			}
		case "thinking":
			if blk.Thinking != "" {
				thinkingParts = append(thinkingParts, blk.Thinking)
			}
			if blk.Thinking != "" || blk.Signature != "" {
				thinkingBlocks = append(thinkingBlocks, ThinkingBlock{
					Thinking:  blk.Thinking,
					Signature: blk.Signature,
				})
			}
		case "tool_use":
			id := blk.ID
			if id == "" {
				id = fmt.Sprintf("toolu_%d", i+1)
			}
			args := strings.TrimSpace(string(blk.Input))
			if args == "" {
				args = "{}"
			}
			toolCalls = append(toolCalls, ToolCall{
				ID:        id,
				Name:      blk.Name,
				Arguments: args,
			})
		}
	}

	promptTokens := parsed.Usage.InputTokens + parsed.Usage.CacheCreationInputTokens + parsed.Usage.CacheReadInputTokens
	usage := TokenUsage{
		PromptTokens:     promptTokens,
		CompletionTokens: parsed.Usage.OutputTokens,
		CacheReadTokens:  parsed.Usage.CacheReadInputTokens,
		CacheWriteTokens: parsed.Usage.CacheCreationInputTokens,
		TotalTokens:      promptTokens + parsed.Usage.OutputTokens,
	}

	return &GenerateResponse{
		Content:          strings.Join(textParts, ""),
		ReasoningContent: strings.Join(thinkingParts, "\n"),
		ThinkingBlocks:   thinkingBlocks,
		ToolCalls:        toolCalls,
		Usage:            usage,
		Protocol:         "anthropic",
	}, nil
}

// GenerateStream executes a streaming Anthropic Messages API request via SSE.
func (p *AnthropicProvider) GenerateStream(ctx context.Context, req GenerateRequest, onTextDelta func(string) error) (*GenerateResponse, error) {
	return p.GenerateStreamWithCallbacks(ctx, req, StreamCallbacks{OnTextDelta: onTextDelta})
}

// GenerateStreamWithCallbacks executes a streaming Anthropic Messages API request via SSE,
// emitting both text deltas and live thinking deltas.
func (p *AnthropicProvider) GenerateStreamWithCallbacks(ctx context.Context, req GenerateRequest, cb StreamCallbacks) (*GenerateResponse, error) {
	payload := p.buildRequest(req, true)
	resp, err := p.doRequest(ctx, payload, true)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	type activeToolBlock struct {
		id   string
		name string
		args strings.Builder
	}
	type activeThinkingBlock struct {
		thinking  strings.Builder
		signature strings.Builder
	}

	var (
		textBuilder     strings.Builder
		thinkingBuilder strings.Builder
		activeTools     = make(map[int]*activeToolBlock)
		toolOrder       []int
		activeThinking  = make(map[int]*activeThinkingBlock)
		thinkingOrder   []int
		usage           TokenUsage
		gotMessageStop  bool
	)

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	var eventType string
	var dataLines []string

	processEvent := func() error {
		if len(dataLines) == 0 {
			eventType = ""
			return nil
		}
		data := strings.Join(dataLines, "\n")
		dataLines = dataLines[:0]
		evName := eventType
		eventType = ""

		if data == "[DONE]" {
			gotMessageStop = true
			return nil
		}

		var ev struct {
			Type    string `json:"type"`
			Index   int    `json:"index"`
			Message struct {
				Usage anthropicUsage `json:"usage"`
			} `json:"message"`
			ContentBlock struct {
				Type      string          `json:"type"`
				Text      string          `json:"text"`
				Thinking  string          `json:"thinking"`
				Signature string          `json:"signature"`
				ID        string          `json:"id"`
				Name      string          `json:"name"`
				Input     json.RawMessage `json:"input"`
			} `json:"content_block"`
			Delta struct {
				Type        string `json:"type"`
				Text        string `json:"text"`
				Thinking    string `json:"thinking"`
				Signature   string `json:"signature"`
				PartialJSON string `json:"partial_json"`
			} `json:"delta"`
			Usage anthropicUsage `json:"usage"`
			Error struct {
				Type    string `json:"type"`
				Message string `json:"message"`
			} `json:"error"`
		}
		if err := json.Unmarshal([]byte(data), &ev); err != nil {
			return fmt.Errorf("decode anthropic SSE event %q: %w", evName, err)
		}

		typ := ev.Type
		if typ == "" {
			typ = evName
		}

		switch typ {
		case "message_start":
			usage.PromptTokens = ev.Message.Usage.InputTokens + ev.Message.Usage.CacheCreationInputTokens + ev.Message.Usage.CacheReadInputTokens
			usage.CacheReadTokens = ev.Message.Usage.CacheReadInputTokens
			usage.CacheWriteTokens = ev.Message.Usage.CacheCreationInputTokens
		case "content_block_start":
			switch ev.ContentBlock.Type {
			case "text":
				if ev.ContentBlock.Text != "" {
					textBuilder.WriteString(ev.ContentBlock.Text)
					if cb.OnTextDelta != nil {
						if err := cb.OnTextDelta(ev.ContentBlock.Text); err != nil {
							return err
						}
					}
				}
			case "thinking":
				tb := &activeThinkingBlock{}
				if ev.ContentBlock.Thinking != "" {
					tb.thinking.WriteString(ev.ContentBlock.Thinking)
					thinkingBuilder.WriteString(ev.ContentBlock.Thinking)
					if cb.OnReasoningDelta != nil {
						if err := cb.OnReasoningDelta(ev.ContentBlock.Thinking); err != nil {
							return err
						}
					}
				}
				if ev.ContentBlock.Signature != "" {
					tb.signature.WriteString(ev.ContentBlock.Signature)
				}
				activeThinking[ev.Index] = tb
				thinkingOrder = append(thinkingOrder, ev.Index)
			case "tool_use":
				tb := &activeToolBlock{
					id:   ev.ContentBlock.ID,
					name: ev.ContentBlock.Name,
				}
				if trimmed := strings.TrimSpace(string(ev.ContentBlock.Input)); trimmed != "" && trimmed != "{}" {
					tb.args.WriteString(trimmed)
				}
				activeTools[ev.Index] = tb
				toolOrder = append(toolOrder, ev.Index)
			}
		case "content_block_delta":
			switch ev.Delta.Type {
			case "text_delta":
				if ev.Delta.Text != "" {
					textBuilder.WriteString(ev.Delta.Text)
					if cb.OnTextDelta != nil {
						if err := cb.OnTextDelta(ev.Delta.Text); err != nil {
							return err
						}
					}
				}
			case "thinking_delta":
				if ev.Delta.Thinking != "" {
					if tb, ok := activeThinking[ev.Index]; ok {
						tb.thinking.WriteString(ev.Delta.Thinking)
					}
					thinkingBuilder.WriteString(ev.Delta.Thinking)
					if cb.OnReasoningDelta != nil {
						if err := cb.OnReasoningDelta(ev.Delta.Thinking); err != nil {
							return err
						}
					}
				}
			case "signature_delta":
				if ev.Delta.Signature != "" {
					tb, ok := activeThinking[ev.Index]
					if !ok {
						tb = &activeThinkingBlock{}
						activeThinking[ev.Index] = tb
						thinkingOrder = append(thinkingOrder, ev.Index)
					}
					tb.signature.WriteString(ev.Delta.Signature)
				}
			case "input_json_delta":
				if tb, ok := activeTools[ev.Index]; ok {
					tb.args.WriteString(ev.Delta.PartialJSON)
					if ev.Delta.PartialJSON != "" && cb.OnToolArgDelta != nil {
						cb.OnToolArgDelta(tb.id, tb.name, ev.Delta.PartialJSON)
					}
				}
			}
		case "message_delta":
			if ev.Usage.OutputTokens > 0 {
				usage.CompletionTokens = ev.Usage.OutputTokens
			}
		case "message_stop":
			gotMessageStop = true
		case "error":
			msg := ev.Error.Message
			if ev.Error.Type != "" && msg != "" {
				msg = ev.Error.Type + ": " + msg
			}
			if msg == "" {
				msg = "unknown stream error"
			}
			if ev.Error.Type == "overloaded_error" {
				return &HTTPStatusError{Provider: "anthropic", StatusCode: 529, Message: msg}
			}
			return fmt.Errorf("anthropic stream error: %s", msg)
		}
		return nil
	}

	for scanner.Scan() {
		line := strings.TrimRight(scanner.Text(), "\r")
		if line == "" {
			if err := processEvent(); err != nil {
				return nil, err
			}
			continue
		}
		if strings.HasPrefix(line, ":") {
			continue
		}
		if strings.HasPrefix(line, "event:") {
			eventType = strings.TrimSpace(strings.TrimPrefix(line, "event:"))
		} else if strings.HasPrefix(line, "data:") {
			dataLines = append(dataLines, strings.TrimSpace(strings.TrimPrefix(line, "data:")))
		}
	}
	if err := scanner.Err(); err != nil {
		return nil, err
	}
	if len(dataLines) > 0 {
		if err := processEvent(); err != nil {
			return nil, err
		}
	}
	if !gotMessageStop {
		return nil, io.ErrUnexpectedEOF
	}

	toolCalls := make([]ToolCall, 0, len(toolOrder))
	for i, idx := range toolOrder {
		tb := activeTools[idx]
		id := tb.id
		if id == "" {
			id = fmt.Sprintf("toolu_%d", i+1)
		}
		args := strings.TrimSpace(tb.args.String())
		if args == "" {
			args = "{}"
		}
		toolCalls = append(toolCalls, ToolCall{
			ID:        id,
			Name:      tb.name,
			Arguments: args,
		})
	}

	var thinkingBlocks []ThinkingBlock
	if len(thinkingOrder) > 0 {
		thinkingBlocks = make([]ThinkingBlock, 0, len(thinkingOrder))
		for _, idx := range thinkingOrder {
			tb := activeThinking[idx]
			if tb.thinking.Len() > 0 || tb.signature.Len() > 0 {
				thinkingBlocks = append(thinkingBlocks, ThinkingBlock{
					Thinking:  tb.thinking.String(),
					Signature: tb.signature.String(),
				})
			}
		}
	}

	usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens
	return &GenerateResponse{
		Content:          textBuilder.String(),
		ReasoningContent: thinkingBuilder.String(),
		ThinkingBlocks:   thinkingBlocks,
		ToolCalls:        toolCalls,
		Usage:            usage,
		Protocol:         "anthropic",
	}, nil
}
