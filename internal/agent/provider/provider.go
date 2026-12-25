// Package provider encapsulates LLM wire protocols and auto-negotiation.
package provider

import (
	"context"

	"github.com/hoangndst/buddy-agent/internal/tools"
	"github.com/openai/openai-go"
)

// ModelProvider abstracts wire protocols for the agent execution engine.
type ModelProvider interface {
	// Protocol returns the canonical wire protocol identifier ("chat", "responses", or "auto").
	Protocol() string
	// Generate executes a completion or response step with the underlying LLM service.
	Generate(ctx context.Context, req GenerateRequest) (*GenerateResponse, error)
}

// StreamModelProvider is an optional provider capability. Providers that do not
// implement it continue to work through ModelProvider.Generate.
type StreamModelProvider interface {
	GenerateStream(ctx context.Context, req GenerateRequest, onTextDelta func(string) error) (*GenerateResponse, error)
}

// StreamCallbacks receives live text, reasoning, and tool-argument deltas during streaming generation.
type StreamCallbacks struct {
	OnTextDelta      func(string) error
	OnReasoningDelta func(string) error
	OnToolArgDelta   func(toolID, toolName, argDelta string)
}

// ReasoningStreamProvider is an optional provider capability that streams both
// user-visible text deltas and live reasoning/thinking deltas.
type ReasoningStreamProvider interface {
	GenerateStreamWithCallbacks(ctx context.Context, req GenerateRequest, cb StreamCallbacks) (*GenerateResponse, error)
}

// GenerateRequest defines canonical parameters for an LLM turn.
type GenerateRequest struct {
	Model                       string
	Messages                    []openai.ChatCompletionMessageParamUnion
	PendingImages               []ImagePart
	Tools                       []tools.Tool
	ReasoningEffort             string
	MaxTokens                   int
	IsLocal                     bool
	LocalNumCtx                 int
	ThinkingBlocksByToolCall    map[string][]ThinkingBlock
	ThoughtSignaturesByToolCall map[string]string
}

// ThinkingBlock captures a provider-issued thinking/reasoning block with its
// opaque signature for faithful multi-turn replay (e.g. Anthropic thinking blocks).
type ThinkingBlock struct {
	Thinking  string `json:"thinking,omitempty"`
	Signature string `json:"signature,omitempty"`
}

// Message is a provider-neutral message carrying optional multimodal image attachments.
type Message struct {
	Role    string
	Content string
	Images  []ImagePart
}

// ToolCall represents a normalized tool call invocation.
type ToolCall struct {
	ID               string
	Name             string
	Arguments        string
	ThoughtSignature string `json:"thought_signature,omitempty"`
}

// TokenUsage holds prompt, completion, cache, and reasoning token metrics.
type TokenUsage struct {
	PromptTokens     int64
	CompletionTokens int64
	ReasoningTokens  int64
	CacheReadTokens  int64
	CacheWriteTokens int64
	TotalTokens      int64
}

// Usage is an alias for TokenUsage.
type Usage = TokenUsage

// GenerateResponse holds the normalized output from an LLM step.
type GenerateResponse struct {
	Content          string
	ReasoningContent string
	ThinkingBlocks   []ThinkingBlock
	ToolCalls        []ToolCall
	Usage            TokenUsage
	Protocol         string
}

// ToChatMessage converts normalized GenerateResponse into an openai.ChatCompletionMessage
// for seamless commitment into history.Session without breaking the TurnBlock data model.
func (r *GenerateResponse) ToChatMessage() openai.ChatCompletionMessage {
	msg := openai.ChatCompletionMessage{
		Content: r.Content,
	}
	if len(r.ToolCalls) > 0 {
		msg.ToolCalls = make([]openai.ChatCompletionMessageToolCall, len(r.ToolCalls))
		for i, tc := range r.ToolCalls {
			msg.ToolCalls[i] = openai.ChatCompletionMessageToolCall{
				ID: tc.ID,
				Function: openai.ChatCompletionMessageToolCallFunction{
					Name:      tc.Name,
					Arguments: tc.Arguments,
				},
			}
		}
	}
	return msg
}
