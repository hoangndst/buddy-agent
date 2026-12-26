package provider

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"

	"github.com/hoangndst/buddy-agent/internal/tools"
	"github.com/openai/openai-go"
	"github.com/openai/openai-go/option"
	"github.com/openai/openai-go/packages/param"
	"github.com/openai/openai-go/packages/respjson"
	"github.com/openai/openai-go/shared"
)

// ChatCompletionsProvider implements ModelProvider for the /v1/chat/completions endpoint.
type ChatCompletionsProvider struct {
	client *openai.Client
}

// NewChatCompletionsProvider initializes a ChatCompletionsProvider.
func NewChatCompletionsProvider(client *openai.Client) *ChatCompletionsProvider {
	return &ChatCompletionsProvider{client: client}
}

// Protocol returns "chat".
func (p *ChatCompletionsProvider) Protocol() string {
	return "chat"
}

// Generate executes a chat completion step.
func (p *ChatCompletionsProvider) Generate(ctx context.Context, req GenerateRequest) (*GenerateResponse, error) {
	params, opts := chatCompletionParams(req)
	resp, err := p.client.Chat.Completions.New(ctx, params, opts...)
	if err != nil {
		return nil, err
	}
	return normalizeChatCompletion(resp)
}

// GenerateStream streams user-visible text while buffering tool arguments until
// the provider has completed the response.
func (p *ChatCompletionsProvider) GenerateStream(ctx context.Context, req GenerateRequest, onTextDelta func(string) error) (*GenerateResponse, error) {
	return p.GenerateStreamWithCallbacks(ctx, req, StreamCallbacks{OnTextDelta: onTextDelta})
}

// GenerateStreamWithCallbacks streams user-visible text and any reasoning_content
// or reasoning delta chunks while buffering tool arguments until completion.
func (p *ChatCompletionsProvider) GenerateStreamWithCallbacks(ctx context.Context, req GenerateRequest, cb StreamCallbacks) (*GenerateResponse, error) {
	params, opts := chatCompletionParams(req)
	params.StreamOptions = openai.ChatCompletionStreamOptionsParam{IncludeUsage: openai.Bool(true)}
	stream := p.client.Chat.Completions.NewStreaming(ctx, params, opts...)
	defer func() { _ = stream.Close() }()

	var accumulated openai.ChatCompletionAccumulator
	var reasoningBuilder strings.Builder
	type streamToolInfo struct {
		id   string
		name string
	}
	activeTools := make(map[int64]streamToolInfo)
	for stream.Next() {
		chunk := stream.Current()
		if !accumulated.AddChunk(chunk) {
			return nil, fmt.Errorf("chat completion stream returned inconsistent chunks")
		}
		if len(chunk.Choices) > 0 {
			delta := chunk.Choices[0].Delta
			if reasoningDelta := extractExtraReasoningString(delta.JSON.ExtraFields, delta.RawJSON()); reasoningDelta != "" {
				reasoningBuilder.WriteString(reasoningDelta)
				if cb.OnReasoningDelta != nil {
					if err := cb.OnReasoningDelta(reasoningDelta); err != nil {
						return nil, err
					}
				}
			}
			if delta.Content != "" && cb.OnTextDelta != nil {
				if err := cb.OnTextDelta(delta.Content); err != nil {
					return nil, err
				}
			}
			for _, tc := range delta.ToolCalls {
				info := activeTools[tc.Index]
				if tc.ID != "" {
					info.id = tc.ID
				}
				if tc.Function.Name != "" {
					info.name = tc.Function.Name
				}
				activeTools[tc.Index] = info
				if tc.Function.Arguments != "" && cb.OnToolArgDelta != nil {
					cb.OnToolArgDelta(info.id, info.name, tc.Function.Arguments)
				}
			}
		}
	}
	if err := stream.Err(); err != nil {
		return nil, err
	}
	if len(accumulated.Choices) == 0 || accumulated.Choices[0].FinishReason == "" {
		return nil, fmt.Errorf("chat completion stream ended without a finish reason for the selected choice")
	}
	resp, err := normalizeChatCompletion(&accumulated.ChatCompletion)
	if err != nil {
		return nil, err
	}
	if resp.ReasoningContent == "" && reasoningBuilder.Len() > 0 {
		resp.ReasoningContent = reasoningBuilder.String()
	}
	return resp, nil
}

func extractExtraReasoningString(extra map[string]respjson.Field, rawJSON string) string {
	for _, key := range []string{"reasoning_content", "reasoning"} {
		if field, ok := extra[key]; ok {
			raw := strings.TrimSpace(field.Raw())
			if raw != "" && raw != "null" {
				var text string
				if err := json.Unmarshal([]byte(raw), &text); err == nil && text != "" {
					return text
				}
			}
		}
	}
	rawJSON = strings.TrimSpace(rawJSON)
	if rawJSON == "" {
		return ""
	}
	var env struct {
		ReasoningContent string `json:"reasoning_content"`
		Reasoning        string `json:"reasoning"`
	}
	if err := json.Unmarshal([]byte(rawJSON), &env); err == nil {
		if env.ReasoningContent != "" {
			return env.ReasoningContent
		}
		if env.Reasoning != "" {
			return env.Reasoning
		}
	}
	return ""
}

func chatCompletionParams(req GenerateRequest) (openai.ChatCompletionNewParams, []option.RequestOption) {
	params := openai.ChatCompletionNewParams{
		Model:    req.Model,
		Messages: attachImagesToLastUserMessage(req.Messages, req.PendingImages),
	}

	if req.MaxTokens > 0 {
		params.MaxCompletionTokens = openai.Int(int64(req.MaxTokens))
	}

	if len(req.Tools) > 0 {
		openaiTools := make([]openai.ChatCompletionToolParam, 0, len(req.Tools))
		for _, t := range req.Tools {
			openaiTools = append(openaiTools, openai.ChatCompletionToolParam{
				Function: shared.FunctionDefinitionParam{
					Name:        t.Name(),
					Description: param.NewOpt(t.Description()),
					Parameters:  tools.CanonicalizeParameters(t.Parameters()),
				},
			})
		}
		params.Tools = openaiTools
	}

	var opts []option.RequestOption
	if req.IsLocal && req.LocalNumCtx > 0 {
		opts = append(opts, option.WithJSONSet("options.num_ctx", req.LocalNumCtx))
	}
	if req.ReasoningEffort != "" {
		opts = append(opts, option.WithJSONSet("reasoning_effort", req.ReasoningEffort))
	}

	return params, opts
}

func normalizeChatCompletion(resp *openai.ChatCompletion) (*GenerateResponse, error) {
	if len(resp.Choices) == 0 {
		return nil, fmt.Errorf("received empty choices array from chat completions API")
	}

	choice := resp.Choices[0]
	toolCalls := make([]ToolCall, 0, len(choice.Message.ToolCalls))
	for i, tc := range choice.Message.ToolCalls {
		id := tc.ID
		if id == "" {
			id = fmt.Sprintf("call_%d_%d", 1, i)
		}
		toolCalls = append(toolCalls, ToolCall{
			ID:        id,
			Name:      tc.Function.Name,
			Arguments: tc.Function.Arguments,
		})
	}

	var reasoningTokens int64
	if resp.Usage.CompletionTokensDetails.ReasoningTokens > 0 {
		reasoningTokens = resp.Usage.CompletionTokensDetails.ReasoningTokens
	}

	usage := TokenUsage{
		PromptTokens:     resp.Usage.PromptTokens,
		CompletionTokens: resp.Usage.CompletionTokens,
		ReasoningTokens:  reasoningTokens,
		CacheReadTokens:  resp.Usage.PromptTokensDetails.CachedTokens,
		TotalTokens:      resp.Usage.TotalTokens,
	}

	return &GenerateResponse{
		Content:          choice.Message.Content,
		ReasoningContent: extractExtraReasoningString(choice.Message.JSON.ExtraFields, choice.Message.RawJSON()),
		ToolCalls:        toolCalls,
		Usage:            usage,
		Protocol:         "chat",
	}, nil
}
