package provider

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"

	"github.com/hoangndst/buddy-agent/internal/tools"
	"github.com/openai/openai-go"
)

// DefaultGeminiBaseURL is the default Google Gemini REST API base URL.
const DefaultGeminiBaseURL = "https://generativelanguage.googleapis.com"

// GeminiConfig configures GeminiProvider.
type GeminiConfig struct {
	BaseURL    string
	APIKey     string
	HTTPClient *http.Client
}

// GeminiProvider implements ModelProvider and StreamModelProvider for the
// Google Gemini REST API (generateContent / streamGenerateContent?alt=sse).
type GeminiProvider struct {
	baseURL    string
	apiKey     string
	httpClient *http.Client
}

// NewGeminiProvider initializes a GeminiProvider.
func NewGeminiProvider(cfg GeminiConfig) *GeminiProvider {
	baseURL := strings.TrimSpace(cfg.BaseURL)
	if baseURL == "" {
		baseURL = DefaultGeminiBaseURL
	}
	httpClient := cfg.HTTPClient
	if httpClient == nil {
		httpClient = http.DefaultClient
	}
	return &GeminiProvider{
		baseURL:    strings.TrimRight(baseURL, "/"),
		apiKey:     cfg.APIKey,
		httpClient: httpClient,
	}
}

// Protocol returns "gemini".
func (p *GeminiProvider) Protocol() string {
	return "gemini"
}

type geminiInlineData struct {
	MimeType string `json:"mimeType"`
	Data     string `json:"data"`
}

type geminiPart struct {
	Text             string                  `json:"text,omitempty"`
	Thought          bool                    `json:"thought,omitempty"`
	ThoughtSignature string                  `json:"thoughtSignature,omitempty"`
	InlineData       *geminiInlineData       `json:"inlineData,omitempty"`
	FunctionCall     *geminiFunctionCall     `json:"functionCall,omitempty"`
	FunctionResponse *geminiFunctionResponse `json:"functionResponse,omitempty"`
}

type geminiFunctionCall struct {
	ID   string         `json:"id,omitempty"`
	Name string         `json:"name"`
	Args map[string]any `json:"args,omitempty"`
}

type geminiFunctionResponse struct {
	ID       string         `json:"id,omitempty"`
	Name     string         `json:"name"`
	Response map[string]any `json:"response"`
}

type geminiContent struct {
	Role  string       `json:"role,omitempty"`
	Parts []geminiPart `json:"parts"`
}

type geminiFunctionDeclaration struct {
	Name        string `json:"name"`
	Description string `json:"description,omitempty"`
	Parameters  any    `json:"parameters,omitempty"`
}

type geminiTool struct {
	FunctionDeclarations []geminiFunctionDeclaration `json:"functionDeclarations"`
}

type geminiThinkingConfig struct {
	IncludeThoughts bool `json:"includeThoughts"`
	ThinkingBudget  int  `json:"thinkingBudget,omitempty"`
}

type geminiGenerationConfig struct {
	MaxOutputTokens int                   `json:"maxOutputTokens,omitempty"`
	ThinkingConfig  *geminiThinkingConfig `json:"thinkingConfig,omitempty"`
}

type geminiRequest struct {
	SystemInstruction *geminiContent          `json:"systemInstruction,omitempty"`
	Contents          []geminiContent         `json:"contents"`
	Tools             []geminiTool            `json:"tools,omitempty"`
	GenerationConfig  *geminiGenerationConfig `json:"generationConfig,omitempty"`
}

type geminiUsageMetadata struct {
	PromptTokenCount        int64 `json:"promptTokenCount"`
	CandidatesTokenCount    int64 `json:"candidatesTokenCount"`
	CachedContentTokenCount int64 `json:"cachedContentTokenCount"`
	ThoughtsTokenCount      int64 `json:"thoughtsTokenCount"`
	TotalTokenCount         int64 `json:"totalTokenCount"`
}

type geminiResponse struct {
	Candidates []struct {
		Content      geminiContent `json:"content"`
		FinishReason string        `json:"finishReason"`
	} `json:"candidates"`
	UsageMetadata geminiUsageMetadata `json:"usageMetadata"`
}

type geminiErrorEnvelope struct {
	Error struct {
		Code    int    `json:"code"`
		Message string `json:"message"`
		Status  string `json:"status"`
	} `json:"error"`
}

func (p *GeminiProvider) endpointURL(model string, stream bool) string {
	escapedModel := url.PathEscape(strings.TrimPrefix(model, "models/"))
	action := "generateContent"
	if stream {
		action = "streamGenerateContent?alt=sse"
	}
	base := p.baseURL
	if strings.HasSuffix(base, "/v1beta") || strings.HasSuffix(base, "/v1") {
		return fmt.Sprintf("%s/models/%s:%s", base, escapedModel, action)
	}
	return fmt.Sprintf("%s/v1beta/models/%s:%s", base, escapedModel, action)
}

func (p *GeminiProvider) buildRequest(req GenerateRequest) geminiRequest {
	sysInstruction, contents := mapMessagesToGeminiWithSignatures(attachImagesToLastUserMessage(req.Messages, req.PendingImages), req.ThoughtSignaturesByToolCall)

	var gemTools []geminiTool
	if len(req.Tools) > 0 {
		decls := make([]geminiFunctionDeclaration, 0, len(req.Tools))
		for _, t := range req.Tools {
			decls = append(decls, geminiFunctionDeclaration{
				Name:        t.Name(),
				Description: t.Description(),
				Parameters:  sanitizeGeminiSchema(tools.CanonicalizeParameters(t.Parameters())),
			})
		}
		gemTools = []geminiTool{{FunctionDeclarations: decls}}
	}

	var genCfg *geminiGenerationConfig
	if req.MaxTokens > 0 || req.ReasoningEffort != "" {
		genCfg = &geminiGenerationConfig{
			MaxOutputTokens: req.MaxTokens,
		}
		switch strings.ToLower(strings.TrimSpace(req.ReasoningEffort)) {
		case "low":
			genCfg.ThinkingConfig = &geminiThinkingConfig{IncludeThoughts: true, ThinkingBudget: 2048}
		case "medium":
			genCfg.ThinkingConfig = &geminiThinkingConfig{IncludeThoughts: true, ThinkingBudget: 4096}
		case "high":
			genCfg.ThinkingConfig = &geminiThinkingConfig{IncludeThoughts: true, ThinkingBudget: 8192}
		}
	}

	return geminiRequest{
		SystemInstruction: sysInstruction,
		Contents:          contents,
		Tools:             gemTools,
		GenerationConfig:  genCfg,
	}
}

func sanitizeGeminiSchema(schema any) any {
	switch v := schema.(type) {
	case map[string]any:
		out := make(map[string]any, len(v))
		for k, val := range v {
			if k == "additionalProperties" || k == "$schema" {
				continue
			}
			out[k] = sanitizeGeminiSchema(val)
		}
		return out
	case []any:
		out := make([]any, len(v))
		for i, item := range v {
			out[i] = sanitizeGeminiSchema(item)
		}
		return out
	default:
		// Handle shared.FunctionParameters (which has underlying type map[string]any)
		if b, err := json.Marshal(v); err == nil {
			var m map[string]any
			if json.Unmarshal(b, &m) == nil {
				return sanitizeGeminiSchema(m)
			}
		}
		return v
	}
}

func mapMessagesToGemini(msgs []openai.ChatCompletionMessageParamUnion) (*geminiContent, []geminiContent) {
	return mapMessagesToGeminiWithSignatures(msgs, nil)
}

func mapMessagesToGeminiWithSignatures(msgs []openai.ChatCompletionMessageParamUnion, thoughtSigs map[string]string) (*geminiContent, []geminiContent) {
	var sysParts []geminiPart
	var contents []geminiContent
	callIDToName := make(map[string]string)

	appendContent := func(role string, parts ...geminiPart) {
		if len(parts) == 0 {
			return
		}
		if len(contents) > 0 && contents[len(contents)-1].Role == role {
			contents[len(contents)-1].Parts = append(contents[len(contents)-1].Parts, parts...)
			return
		}
		contents = append(contents, geminiContent{
			Role:  role,
			Parts: parts,
		})
	}

	for _, msg := range msgs {
		if msg.OfSystem != nil {
			if msg.OfSystem.Content.OfString.Valid() && msg.OfSystem.Content.OfString.Value != "" {
				sysParts = append(sysParts, geminiPart{Text: msg.OfSystem.Content.OfString.Value})
			}
			continue
		}
		if msg.OfDeveloper != nil {
			if msg.OfDeveloper.Content.OfString.Valid() && msg.OfDeveloper.Content.OfString.Value != "" {
				sysParts = append(sysParts, geminiPart{Text: msg.OfDeveloper.Content.OfString.Value})
			}
			continue
		}
		if msg.OfUser != nil {
			if msg.OfUser.Content.OfString.Valid() {
				appendContent("user", geminiPart{Text: msg.OfUser.Content.OfString.Value})
			} else if len(msg.OfUser.Content.OfArrayOfContentParts) > 0 {
				var parts []geminiPart
				for _, part := range msg.OfUser.Content.OfArrayOfContentParts {
					if part.OfText != nil {
						parts = append(parts, geminiPart{Text: part.OfText.Text})
					} else if part.OfImageURL != nil {
						if img, ok := parseImageDataURI(part.OfImageURL.ImageURL.URL); ok {
							parts = append(parts, geminiPart{
								InlineData: &geminiInlineData{
									MimeType: img.MIMEType,
									Data:     img.Base64Data,
								},
							})
						}
					}
				}
				appendContent("user", parts...)
			}
			continue
		}
		if msg.OfAssistant != nil {
			var parts []geminiPart
			if msg.OfAssistant.Content.OfString.Valid() && msg.OfAssistant.Content.OfString.Value != "" {
				parts = append(parts, geminiPart{Text: msg.OfAssistant.Content.OfString.Value})
			}
			for _, tc := range msg.OfAssistant.ToolCalls {
				callIDToName[tc.ID] = tc.Function.Name
				argsMap := map[string]any{}
				if trimmed := strings.TrimSpace(tc.Function.Arguments); trimmed != "" {
					_ = json.Unmarshal([]byte(trimmed), &argsMap)
				}
				parts = append(parts, geminiPart{
					ThoughtSignature: thoughtSigs[tc.ID],
					FunctionCall: &geminiFunctionCall{
						ID:   tc.ID,
						Name: tc.Function.Name,
						Args: argsMap,
					},
				})
			}
			appendContent("model", parts...)
			continue
		}
		if msg.OfTool != nil {
			content := ""
			if msg.OfTool.Content.OfString.Valid() {
				content = msg.OfTool.Content.OfString.Value
			}
			funcName := callIDToName[msg.OfTool.ToolCallID]
			if funcName == "" {
				funcName = "tool"
			}
			appendContent("user", geminiPart{
				FunctionResponse: &geminiFunctionResponse{
					ID:       msg.OfTool.ToolCallID,
					Name:     funcName,
					Response: map[string]any{"output": content},
				},
			})
			continue
		}
	}

	var sysInstruction *geminiContent
	if len(sysParts) > 0 {
		sysInstruction = &geminiContent{Parts: sysParts}
	}
	return sysInstruction, contents
}

func (p *GeminiProvider) doRequest(ctx context.Context, model string, payload geminiRequest, stream bool) (*http.Response, error) {
	bodyBytes, err := json.Marshal(payload)
	if err != nil {
		return nil, fmt.Errorf("marshal gemini request: %w", err)
	}
	httpReq, err := http.NewRequestWithContext(ctx, http.MethodPost, p.endpointURL(model, stream), bytes.NewReader(bodyBytes))
	if err != nil {
		return nil, fmt.Errorf("create gemini request: %w", err)
	}
	httpReq.Header.Set("Content-Type", "application/json")
	if p.apiKey != "" {
		httpReq.Header.Set("x-goog-api-key", p.apiKey)
	}
	if stream {
		httpReq.Header.Set("Accept", "text/event-stream")
	}

	resp, err := p.httpClient.Do(httpReq)
	if err != nil {
		return nil, err
	}
	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		defer func() { _ = resp.Body.Close() }()
		return nil, parseGeminiHTTPError(resp)
	}
	return resp, nil
}

func parseGeminiHTTPError(resp *http.Response) error {
	raw, _ := io.ReadAll(io.LimitReader(resp.Body, 64*1024))
	var env geminiErrorEnvelope
	msg := ""
	if json.Unmarshal(raw, &env) == nil && env.Error.Message != "" {
		if env.Error.Status != "" {
			msg = env.Error.Status + ": " + env.Error.Message
		} else {
			msg = env.Error.Message
		}
	}
	return &HTTPStatusError{
		Provider:   "gemini",
		StatusCode: resp.StatusCode,
		Message:    msg,
		Body:       strings.TrimSpace(string(raw)),
		RetryAfter: ParseRetryAfter(resp.Header.Get("Retry-After")),
	}
}

func consumeGeminiChunk(
	chunk *geminiResponse,
	textBuilder *strings.Builder,
	thoughtBuilder *strings.Builder,
	thinkingBlocks *[]ThinkingBlock,
	toolCalls *[]ToolCall,
	usage *TokenUsage,
	cb StreamCallbacks,
) error {
	if chunk.UsageMetadata.PromptTokenCount > 0 || chunk.UsageMetadata.CandidatesTokenCount > 0 || chunk.UsageMetadata.CachedContentTokenCount > 0 || chunk.UsageMetadata.ThoughtsTokenCount > 0 || chunk.UsageMetadata.TotalTokenCount > 0 {
		usage.PromptTokens = chunk.UsageMetadata.PromptTokenCount
		usage.CompletionTokens = chunk.UsageMetadata.CandidatesTokenCount
		usage.CacheReadTokens = chunk.UsageMetadata.CachedContentTokenCount
		usage.ReasoningTokens = chunk.UsageMetadata.ThoughtsTokenCount
		usage.TotalTokens = chunk.UsageMetadata.TotalTokenCount
		if usage.TotalTokens == 0 {
			usage.TotalTokens = usage.PromptTokens + usage.CompletionTokens + usage.ReasoningTokens
		}
	}

	if len(chunk.Candidates) == 0 {
		return nil
	}
	for _, part := range chunk.Candidates[0].Content.Parts {
		if part.Thought {
			if part.Text != "" {
				thoughtBuilder.WriteString(part.Text)
				if cb.OnReasoningDelta != nil {
					if err := cb.OnReasoningDelta(part.Text); err != nil {
						return err
					}
				}
			}
			if part.ThoughtSignature != "" && thinkingBlocks != nil {
				*thinkingBlocks = append(*thinkingBlocks, ThinkingBlock{
					Thinking:  part.Text,
					Signature: part.ThoughtSignature,
				})
			}
			continue
		}
		if part.Text != "" {
			textBuilder.WriteString(part.Text)
			if cb.OnTextDelta != nil {
				if err := cb.OnTextDelta(part.Text); err != nil {
					return err
				}
			}
		}
		if part.FunctionCall != nil {
			argsBytes, err := json.Marshal(part.FunctionCall.Args)
			args := "{}"
			if err == nil && len(argsBytes) > 0 && string(argsBytes) != "null" {
				args = string(argsBytes)
			}
			id := part.FunctionCall.ID
			if id == "" {
				id = fmt.Sprintf("call_%d", len(*toolCalls)+1)
			}
			*toolCalls = append(*toolCalls, ToolCall{
				ID:               id,
				Name:             part.FunctionCall.Name,
				Arguments:        args,
				ThoughtSignature: part.ThoughtSignature,
			})
		}
	}
	return nil
}

// Generate executes a non-streaming Gemini generateContent request.
func (p *GeminiProvider) Generate(ctx context.Context, req GenerateRequest) (*GenerateResponse, error) {
	payload := p.buildRequest(req)
	resp, err := p.doRequest(ctx, req.Model, payload, false)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	var parsed geminiResponse
	if err := json.NewDecoder(resp.Body).Decode(&parsed); err != nil {
		return nil, fmt.Errorf("decode gemini response: %w", err)
	}

	var (
		textBuilder    strings.Builder
		thoughtBuilder strings.Builder
		thinkingBlocks []ThinkingBlock
		toolCalls      []ToolCall
		usage          TokenUsage
	)
	if err := consumeGeminiChunk(&parsed, &textBuilder, &thoughtBuilder, &thinkingBlocks, &toolCalls, &usage, StreamCallbacks{}); err != nil {
		return nil, err
	}

	return &GenerateResponse{
		Content:          textBuilder.String(),
		ReasoningContent: thoughtBuilder.String(),
		ThinkingBlocks:   thinkingBlocks,
		ToolCalls:        toolCalls,
		Usage:            usage,
		Protocol:         "gemini",
	}, nil
}

// GenerateStream executes a streaming Gemini streamGenerateContent?alt=sse request.
func (p *GeminiProvider) GenerateStream(ctx context.Context, req GenerateRequest, onTextDelta func(string) error) (*GenerateResponse, error) {
	return p.GenerateStreamWithCallbacks(ctx, req, StreamCallbacks{OnTextDelta: onTextDelta})
}

// GenerateStreamWithCallbacks executes a streaming Gemini streamGenerateContent?alt=sse request,
// emitting both visible text deltas and live thought deltas.
func (p *GeminiProvider) GenerateStreamWithCallbacks(ctx context.Context, req GenerateRequest, cb StreamCallbacks) (*GenerateResponse, error) {
	payload := p.buildRequest(req)
	resp, err := p.doRequest(ctx, req.Model, payload, true)
	if err != nil {
		return nil, err
	}
	defer func() { _ = resp.Body.Close() }()

	var (
		textBuilder    strings.Builder
		thoughtBuilder strings.Builder
		thinkingBlocks []ThinkingBlock
		toolCalls      []ToolCall
		usage          TokenUsage
		sawChunk       bool
	)

	scanner := bufio.NewScanner(resp.Body)
	scanner.Buffer(make([]byte, 0, 64*1024), 4*1024*1024)

	var dataLines []string
	processEvent := func() error {
		if len(dataLines) == 0 {
			return nil
		}
		data := strings.Join(dataLines, "\n")
		dataLines = dataLines[:0]
		if data == "[DONE]" {
			return nil
		}
		var chunk geminiResponse
		if err := json.Unmarshal([]byte(data), &chunk); err != nil {
			return fmt.Errorf("decode gemini SSE chunk: %w", err)
		}
		sawChunk = true
		return consumeGeminiChunk(&chunk, &textBuilder, &thoughtBuilder, &thinkingBlocks, &toolCalls, &usage, cb)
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
		if strings.HasPrefix(line, "data:") {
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
	if !sawChunk {
		return nil, io.ErrUnexpectedEOF
	}

	return &GenerateResponse{
		Content:          textBuilder.String(),
		ReasoningContent: thoughtBuilder.String(),
		ThinkingBlocks:   thinkingBlocks,
		ToolCalls:        toolCalls,
		Usage:            usage,
		Protocol:         "gemini",
	}, nil
}
