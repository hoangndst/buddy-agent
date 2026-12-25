package provider

import (
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/openai/openai-go"
	"github.com/openai/openai-go/option"
)

func TestAnthropicProvider_StreamReasoningDeltas(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		events := []string{
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":10}}}\n\n",
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"Start \"}}\n\n",
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"step 1. \"}}\n\n",
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"step 2.\"}}\n\n",
			"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n",
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n",
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"text_delta\",\"text\":\"Hello \"}}\n\n",
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"text_delta\",\"text\":\"world!\"}}\n\n",
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"usage\":{\"output_tokens\":25}}\n\n",
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
		}
		for _, ev := range events {
			_, _ = io.WriteString(w, ev)
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	defer srv.Close()

	prov := NewAnthropicProvider(AnthropicConfig{
		BaseURL:    srv.URL,
		APIKey:     "sk-ant-test",
		HTTPClient: srv.Client(),
	})

	var reasoningDeltas []string
	var textDeltas []string
	resp, err := prov.GenerateStreamWithCallbacks(context.Background(), GenerateRequest{
		Model:           "claude-sonnet-4-20250514",
		ReasoningEffort: "medium",
		Messages:        []openai.ChatCompletionMessageParamUnion{openai.UserMessage("hi")},
	}, StreamCallbacks{
		OnReasoningDelta: func(d string) error {
			reasoningDeltas = append(reasoningDeltas, d)
			return nil
		},
		OnTextDelta: func(d string) error {
			textDeltas = append(textDeltas, d)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("GenerateStreamWithCallbacks failed: %v", err)
	}

	if got := strings.Join(reasoningDeltas, "|"); got != "Start |step 1. |step 2." {
		t.Fatalf("unexpected reasoning deltas: %q", got)
	}
	if got := strings.Join(textDeltas, "|"); got != "Hello |world!" {
		t.Fatalf("unexpected text deltas: %q", got)
	}
	if resp.ReasoningContent != "Start step 1. step 2." {
		t.Fatalf("expected full ReasoningContent, got %q", resp.ReasoningContent)
	}
	if resp.Content != "Hello world!" {
		t.Fatalf("expected full Content, got %q", resp.Content)
	}
}

func TestGeminiProvider_StreamReasoningDeltas(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		chunks := []string{
			`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"Thinking ","thought":true}]}}]}` + "\n\n",
			`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"deeply...","thought":true}]}}]}` + "\n\n",
			`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"Final "}]}}]}` + "\n\n",
			`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"answer."}]},"finishReason":"STOP"}],"usageMetadata":{"promptTokenCount":12,"candidatesTokenCount":8,"thoughtsTokenCount":5,"totalTokenCount":25}}` + "\n\n",
		}
		for _, ch := range chunks {
			_, _ = io.WriteString(w, ch)
			if flusher != nil {
				flusher.Flush()
			}
		}
	}))
	defer srv.Close()

	prov := NewGeminiProvider(GeminiConfig{
		BaseURL:    srv.URL,
		APIKey:     "test-key",
		HTTPClient: srv.Client(),
	})

	var reasoningDeltas []string
	var textDeltas []string
	resp, err := prov.GenerateStreamWithCallbacks(context.Background(), GenerateRequest{
		Model:           "gemini-2.5-pro",
		ReasoningEffort: "high",
		Messages:        []openai.ChatCompletionMessageParamUnion{openai.UserMessage("solve")},
	}, StreamCallbacks{
		OnReasoningDelta: func(d string) error {
			reasoningDeltas = append(reasoningDeltas, d)
			return nil
		},
		OnTextDelta: func(d string) error {
			textDeltas = append(textDeltas, d)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("GenerateStreamWithCallbacks failed: %v", err)
	}

	if got := strings.Join(reasoningDeltas, "|"); got != "Thinking |deeply..." {
		t.Fatalf("unexpected reasoning deltas: %q", got)
	}
	if got := strings.Join(textDeltas, "|"); got != "Final |answer." {
		t.Fatalf("unexpected text deltas: %q", got)
	}
	if resp.ReasoningContent != "Thinking deeply..." {
		t.Fatalf("expected full ReasoningContent, got %q", resp.ReasoningContent)
	}
	if resp.Content != "Final answer." {
		t.Fatalf("expected full Content, got %q", resp.Content)
	}
	if resp.Usage.ReasoningTokens != 5 {
		t.Fatalf("expected 5 reasoning tokens, got %d", resp.Usage.ReasoningTokens)
	}
}

func TestChatCompletionsProvider_StreamReasoningDeltas(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		chunks := []string{
			`data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"deepseek-r1","choices":[{"index":0,"delta":{"role":"assistant","reasoning_content":"First "}}]}` + "\n\n",
			`data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"deepseek-r1","choices":[{"index":0,"delta":{"reasoning":"thought."}}]}` + "\n\n",
			`data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"deepseek-r1","choices":[{"index":0,"delta":{"content":"Answer"}}]}` + "\n\n",
			`data: {"id":"chatcmpl-1","object":"chat.completion.chunk","created":1,"model":"deepseek-r1","choices":[{"index":0,"delta":{},"finish_reason":"stop"}]}` + "\n\n",
			"data: [DONE]\n\n",
		}
		for _, ch := range chunks {
			_, _ = io.WriteString(w, ch)
		}
	}))
	defer srv.Close()

	client := openai.NewClient(
		option.WithAPIKey("test"),
		option.WithBaseURL(srv.URL),
		option.WithHTTPClient(srv.Client()),
	)
	prov := NewChatCompletionsProvider(&client)

	var reasoningDeltas []string
	var textDeltas []string
	resp, err := prov.GenerateStreamWithCallbacks(context.Background(), GenerateRequest{
		Model:    "deepseek-r1",
		Messages: []openai.ChatCompletionMessageParamUnion{openai.UserMessage("hi")},
	}, StreamCallbacks{
		OnReasoningDelta: func(d string) error {
			reasoningDeltas = append(reasoningDeltas, d)
			return nil
		},
		OnTextDelta: func(d string) error {
			textDeltas = append(textDeltas, d)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("GenerateStreamWithCallbacks failed: %v", err)
	}
	if got := strings.Join(reasoningDeltas, "|"); got != "First |thought." {
		t.Fatalf("unexpected reasoning deltas: %q", got)
	}
	if got := strings.Join(textDeltas, "|"); got != "Answer" {
		t.Fatalf("unexpected text deltas: %q", got)
	}
	if resp.ReasoningContent != "First thought." {
		t.Fatalf("expected ReasoningContent %q, got %q", "First thought.", resp.ReasoningContent)
	}
	if resp.Content != "Answer" {
		t.Fatalf("expected Content %q, got %q", "Answer", resp.Content)
	}
}

func TestResponsesProvider_StreamReasoningDeltas(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		events := []string{
			"event: response.reasoning_summary_text.delta\ndata: {\"type\":\"response.reasoning_summary_text.delta\",\"delta\":\"Plan \"}\n\n",
			"event: response.reasoning_summary_text.delta\ndata: {\"type\":\"response.reasoning_summary_text.delta\",\"delta\":\"A\"}\n\n",
			"event: response.output_text.delta\ndata: {\"type\":\"response.output_text.delta\",\"delta\":\"Done\"}\n\n",
			"event: response.completed\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_1\",\"status\":\"completed\",\"output\":[{\"type\":\"reasoning\",\"id\":\"rs_1\",\"summary\":[{\"type\":\"summary_text\",\"text\":\"Plan A\"}]},{\"type\":\"message\",\"id\":\"msg_1\",\"role\":\"assistant\",\"status\":\"completed\",\"content\":[{\"type\":\"output_text\",\"text\":\"Done\"}]}],\"usage\":{\"input_tokens\":5,\"output_tokens\":4,\"total_tokens\":9,\"output_tokens_details\":{\"reasoning_tokens\":2}}}}\n\n",
		}
		for _, ev := range events {
			_, _ = io.WriteString(w, ev)
		}
	}))
	defer srv.Close()

	client := openai.NewClient(
		option.WithAPIKey("test"),
		option.WithBaseURL(srv.URL),
		option.WithHTTPClient(srv.Client()),
	)
	prov := NewResponsesProvider(&client)

	var reasoningDeltas []string
	var textDeltas []string
	resp, err := prov.GenerateStreamWithCallbacks(context.Background(), GenerateRequest{
		Model:    "o4-mini",
		Messages: []openai.ChatCompletionMessageParamUnion{openai.UserMessage("hi")},
	}, StreamCallbacks{
		OnReasoningDelta: func(d string) error {
			reasoningDeltas = append(reasoningDeltas, d)
			return nil
		},
		OnTextDelta: func(d string) error {
			textDeltas = append(textDeltas, d)
			return nil
		},
	})
	if err != nil {
		t.Fatalf("GenerateStreamWithCallbacks failed: %v", err)
	}
	if got := strings.Join(reasoningDeltas, "|"); got != "Plan |A" {
		t.Fatalf("unexpected reasoning deltas: %q", got)
	}
	if got := strings.Join(textDeltas, "|"); got != "Done" {
		t.Fatalf("unexpected text deltas: %q", got)
	}
	if resp.ReasoningContent != "Plan A" {
		t.Fatalf("expected ReasoningContent %q, got %q", "Plan A", resp.ReasoningContent)
	}
	if resp.Content != "Done" {
		t.Fatalf("expected Content %q, got %q", "Done", resp.Content)
	}
}

type mockReasoningStreamProvider struct {
	attempts atomic.Int32
	fn       func(attempt int32, cb StreamCallbacks) (*GenerateResponse, error)
}

func (m *mockReasoningStreamProvider) Protocol() string { return "anthropic" }
func (m *mockReasoningStreamProvider) Generate(_ context.Context, _ GenerateRequest) (*GenerateResponse, error) {
	return nil, fmt.Errorf("unexpected unary Generate")
}
func (m *mockReasoningStreamProvider) GenerateStream(ctx context.Context, req GenerateRequest, onTextDelta func(string) error) (*GenerateResponse, error) {
	return m.GenerateStreamWithCallbacks(ctx, req, StreamCallbacks{OnTextDelta: onTextDelta})
}
func (m *mockReasoningStreamProvider) GenerateStreamWithCallbacks(_ context.Context, _ GenerateRequest, cb StreamCallbacks) (*GenerateResponse, error) {
	n := m.attempts.Add(1)
	return m.fn(n, cb)
}

func TestRetryProvider_ReasoningDeltaMarksVisibleAndBlocksRetry(t *testing.T) {
	policy := RetryPolicy{
		MaxRetries: 3,
		BaseDelay:  time.Millisecond,
		MaxDelay:   5 * time.Millisecond,
		Sleep:      func(context.Context, time.Duration) error { return nil },
		RandFloat64: func() float64 {
			return 0
		},
	}

	t.Run("no retry after reasoning delta emitted", func(t *testing.T) {
		inner := &mockReasoningStreamProvider{
			fn: func(_ int32, cb StreamCallbacks) (*GenerateResponse, error) {
				if cb.OnReasoningDelta != nil {
					_ = cb.OnReasoningDelta("partial thought")
				}
				return nil, io.ErrUnexpectedEOF
			},
		}
		rp := NewRetryProvider(inner, policy)

		var got []string
		_, err := rp.GenerateStreamWithCallbacks(context.Background(), GenerateRequest{Model: "claude"}, StreamCallbacks{
			OnReasoningDelta: func(d string) error {
				got = append(got, d)
				return nil
			},
		})
		if err == nil {
			t.Fatal("expected error after partial reasoning stream")
		}
		if inner.attempts.Load() != 1 {
			t.Fatalf("expected 1 attempt (no retry after visible reasoning delta), got %d", inner.attempts.Load())
		}
		if strings.Join(got, "") != "partial thought" {
			t.Fatalf("expected reasoning delta forwarded, got %v", got)
		}
	})

	t.Run("retries transient error before any delta emitted", func(t *testing.T) {
		inner := &mockReasoningStreamProvider{
			fn: func(attempt int32, cb StreamCallbacks) (*GenerateResponse, error) {
				if attempt == 1 {
					return nil, &HTTPStatusError{Provider: "anthropic", StatusCode: 529, Message: "overloaded"}
				}
				if cb.OnReasoningDelta != nil {
					_ = cb.OnReasoningDelta("thought")
				}
				if cb.OnTextDelta != nil {
					_ = cb.OnTextDelta("ok")
				}
				return &GenerateResponse{Content: "ok", ReasoningContent: "thought", Protocol: "anthropic"}, nil
			},
		}
		rp := NewRetryProvider(inner, policy)

		var reasoning, text []string
		resp, err := rp.GenerateStreamWithCallbacks(context.Background(), GenerateRequest{Model: "claude"}, StreamCallbacks{
			OnReasoningDelta: func(d string) error {
				reasoning = append(reasoning, d)
				return nil
			},
			OnTextDelta: func(d string) error {
				text = append(text, d)
				return nil
			},
		})
		if err != nil {
			t.Fatalf("expected retry to succeed, got %v", err)
		}
		if inner.attempts.Load() != 2 {
			t.Fatalf("expected 2 attempts, got %d", inner.attempts.Load())
		}
		if strings.Join(reasoning, "") != "thought" || strings.Join(text, "") != "ok" || resp.Content != "ok" {
			t.Fatalf("unexpected result: reasoning=%v text=%v resp=%+v", reasoning, text, resp)
		}
	})
}
