package provider

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/hoangndst/buddy-agent/internal/tools"
	"github.com/openai/openai-go"
)

type stubTool struct {
	name   string
	desc   string
	params any
}

func (s stubTool) Name() string        { return s.name }
func (s stubTool) Description() string { return s.desc }
func (s stubTool) Parameters() any     { return s.params }
func (s stubTool) Execute(_ context.Context, _ json.RawMessage) (string, error) {
	return "ok", nil
}

func TestAnthropicProvider_GenerateWithPromptCachingAndThinking(t *testing.T) {
	var capturedPath string
	var capturedAPIKey string
	var capturedVersion string
	var capturedBody map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedPath = r.URL.Path
		capturedAPIKey = r.Header.Get("x-api-key")
		capturedVersion = r.Header.Get("anthropic-version")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &capturedBody)

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id": "msg_01",
			"type": "message",
			"role": "assistant",
			"content": [
				{"type": "thinking", "thinking": "Let me inspect the file first."},
				{"type": "text", "text": "Checking file."},
				{"type": "tool_use", "id": "toolu_1", "name": "read_file", "input": {"path": "main.go"}}
			],
			"stop_reason": "tool_use",
			"usage": {
				"input_tokens": 100,
				"cache_creation_input_tokens": 20,
				"cache_read_input_tokens": 30,
				"output_tokens": 45
			}
		}`))
	}))
	defer srv.Close()

	prov := NewAnthropicProvider(AnthropicConfig{
		BaseURL:    srv.URL,
		APIKey:     "sk-ant-test",
		HTTPClient: srv.Client(),
	})

	if prov.Protocol() != "anthropic" {
		t.Fatalf("expected protocol anthropic, got %q", prov.Protocol())
	}

	assistantMsg := openai.ChatCompletionAssistantMessageParam{
		ToolCalls: []openai.ChatCompletionMessageToolCallParam{
			{
				ID: "toolu_prev",
				Function: openai.ChatCompletionMessageToolCallFunctionParam{
					Name:      "read_file",
					Arguments: `{"path":"a.go"}`,
				},
			},
		},
	}

	req := GenerateRequest{
		Model:           "claude-sonnet-4-20250514",
		ReasoningEffort: "medium",
		Messages: []openai.ChatCompletionMessageParamUnion{
			openai.SystemMessage("You are a helpful coding assistant."),
			openai.UserMessage("Inspect main.go"),
			{OfAssistant: &assistantMsg},
			openai.ToolMessage("contents of a.go", "toolu_prev"),
			openai.ToolMessage("contents of b.go", "toolu_prev_2"),
		},
		Tools: []tools.Tool{
			stubTool{
				name: "read_file",
				desc: "Read a file",
				params: map[string]any{
					"type": "object",
					"properties": map[string]any{
						"path": map[string]any{"type": "string"},
					},
					"required": []string{"path"},
				},
			},
		},
	}

	resp, err := prov.Generate(context.Background(), req)
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}

	if capturedPath != "/v1/messages" {
		t.Fatalf("expected path /v1/messages, got %q", capturedPath)
	}
	if capturedAPIKey != "sk-ant-test" {
		t.Fatalf("expected x-api-key header, got %q", capturedAPIKey)
	}
	if capturedVersion != DefaultAnthropicVersion {
		t.Fatalf("expected anthropic-version %q, got %q", DefaultAnthropicVersion, capturedVersion)
	}

	// Verify cache_control on system, tools, and history boundary.
	sysArr, ok := capturedBody["system"].([]any)
	if !ok || len(sysArr) != 1 {
		t.Fatalf("expected 1 system block, got %#v", capturedBody["system"])
	}
	sysCC := sysArr[0].(map[string]any)["cache_control"].(map[string]any)
	if sysCC["type"] != "ephemeral" {
		t.Fatalf("expected ephemeral cache_control on system block, got %#v", sysCC)
	}

	toolsArr := capturedBody["tools"].([]any)
	toolCC := toolsArr[len(toolsArr)-1].(map[string]any)["cache_control"].(map[string]any)
	if toolCC["type"] != "ephemeral" {
		t.Fatalf("expected ephemeral cache_control on last tool, got %#v", toolCC)
	}

	// Consecutive tool_result messages must be merged into a single user message,
	// with cache_control on the last content block.
	msgsArr := capturedBody["messages"].([]any)
	if len(msgsArr) != 3 {
		t.Fatalf("expected 3 alternating messages (user, assistant, merged user tool_results), got %d", len(msgsArr))
	}
	lastMsg := msgsArr[2].(map[string]any)
	if lastMsg["role"] != "user" {
		t.Fatalf("expected last message role user, got %v", lastMsg["role"])
	}
	lastBlocks := lastMsg["content"].([]any)
	if len(lastBlocks) != 2 {
		t.Fatalf("expected 2 merged tool_result blocks, got %d", len(lastBlocks))
	}
	histCC := lastBlocks[1].(map[string]any)["cache_control"].(map[string]any)
	if histCC["type"] != "ephemeral" {
		t.Fatalf("expected ephemeral cache_control on history boundary, got %#v", histCC)
	}

	// Verify thinking config was set.
	thinkingCfg := capturedBody["thinking"].(map[string]any)
	if thinkingCfg["type"] != "enabled" {
		t.Fatalf("expected thinking enabled, got %#v", thinkingCfg)
	}

	// Verify parsed response.
	if resp.Content != "Checking file." {
		t.Fatalf("unexpected content: %q", resp.Content)
	}
	if resp.ReasoningContent != "Let me inspect the file first." {
		t.Fatalf("unexpected reasoning: %q", resp.ReasoningContent)
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].ID != "toolu_1" || resp.ToolCalls[0].Name != "read_file" || resp.ToolCalls[0].Arguments != `{"path": "main.go"}` {
		t.Fatalf("unexpected tool calls: %+v", resp.ToolCalls)
	}
	if resp.Usage.PromptTokens != 150 || resp.Usage.CompletionTokens != 45 || resp.Usage.TotalTokens != 195 {
		t.Fatalf("unexpected usage: %+v", resp.Usage)
	}
}

func TestAnthropicProvider_GenerateStreamSSE(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		flusher, _ := w.(http.Flusher)
		events := []string{
			"event: message_start\ndata: {\"type\":\"message_start\",\"message\":{\"usage\":{\"input_tokens\":50,\"cache_read_input_tokens\":10}}}\n\n",
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":0,\"content_block\":{\"type\":\"thinking\",\"thinking\":\"\"}}\n\n",
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"Step 1: \"}}\n\n",
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":0,\"delta\":{\"type\":\"thinking_delta\",\"thinking\":\"read file\"}}\n\n",
			"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":0}\n\n",
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":1,\"content_block\":{\"type\":\"text\",\"text\":\"\"}}\n\n",
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"text_delta\",\"text\":\"Hello \"}}\n\n",
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":1,\"delta\":{\"type\":\"text_delta\",\"text\":\"world!\"}}\n\n",
			"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":1}\n\n",
			"event: content_block_start\ndata: {\"type\":\"content_block_start\",\"index\":2,\"content_block\":{\"type\":\"tool_use\",\"id\":\"toolu_stream\",\"name\":\"search_files\",\"input\":{}}}\n\n",
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":2,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"{\\\"query\\\":\"}}\n\n",
			"event: content_block_delta\ndata: {\"type\":\"content_block_delta\",\"index\":2,\"delta\":{\"type\":\"input_json_delta\",\"partial_json\":\"\\\"TODO\\\"}\"}}\n\n",
			"event: content_block_stop\ndata: {\"type\":\"content_block_stop\",\"index\":2}\n\n",
			"event: message_delta\ndata: {\"type\":\"message_delta\",\"delta\":{\"stop_reason\":\"tool_use\"},\"usage\":{\"output_tokens\":25}}\n\n",
			"event: message_stop\ndata: {\"type\":\"message_stop\"}\n\n",
		}
		for _, ev := range events {
			_, _ = w.Write([]byte(ev))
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

	var deltas []string
	resp, err := prov.GenerateStream(context.Background(), GenerateRequest{
		Model:    "claude-sonnet-4-20250514",
		Messages: []openai.ChatCompletionMessageParamUnion{openai.UserMessage("hi")},
	}, func(delta string) error {
		deltas = append(deltas, delta)
		return nil
	})
	if err != nil {
		t.Fatalf("GenerateStream failed: %v", err)
	}

	if strings.Join(deltas, "") != "Hello world!" || len(deltas) != 2 {
		t.Fatalf("unexpected deltas: %#v", deltas)
	}
	if resp.Content != "Hello world!" {
		t.Fatalf("unexpected content: %q", resp.Content)
	}
	if resp.ReasoningContent != "Step 1: read file" {
		t.Fatalf("unexpected reasoning: %q", resp.ReasoningContent)
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].ID != "toolu_stream" || resp.ToolCalls[0].Name != "search_files" || resp.ToolCalls[0].Arguments != `{"query":"TODO"}` {
		t.Fatalf("unexpected tool calls: %+v", resp.ToolCalls)
	}
	if resp.Usage.PromptTokens != 60 || resp.Usage.CompletionTokens != 25 || resp.Usage.TotalTokens != 85 {
		t.Fatalf("unexpected usage: %+v", resp.Usage)
	}
}

func TestGeminiProvider_GenerateAndStreamSSE(t *testing.T) {
	var capturedPath string
	var capturedQuery string
	var capturedAPIKey string
	var capturedBody map[string]any

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedPath = r.URL.Path
		capturedQuery = r.URL.RawQuery
		capturedAPIKey = r.Header.Get("x-goog-api-key")
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &capturedBody)

		if strings.Contains(r.URL.Path, ":streamGenerateContent") {
			w.Header().Set("Content-Type", "text/event-stream")
			chunks := []string{
				`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"Thinking through options...","thought":true}]}}]}` + "\n\n",
				`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"Part 1 "}]}}]}` + "\n\n",
				`data: {"candidates":[{"content":{"role":"model","parts":[{"text":"Part 2"},{"functionCall":{"name":"read_file","args":{"path":"README.md"}}}]}}],"usageMetadata":{"promptTokenCount":40,"candidatesTokenCount":15,"thoughtsTokenCount":12,"totalTokenCount":67}}` + "\n\n",
			}
			for _, c := range chunks {
				_, _ = w.Write([]byte(c))
			}
			return
		}

		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"candidates": [{
				"content": {
					"role": "model",
					"parts": [
						{"text": "Internal thought", "thought": true},
						{"text": "Direct answer"}
					]
				},
				"finishReason": "STOP"
			}],
			"usageMetadata": {
				"promptTokenCount": 20,
				"candidatesTokenCount": 10,
				"thoughtsTokenCount": 5,
				"totalTokenCount": 35
			}
		}`))
	}))
	defer srv.Close()

	prov := NewGeminiProvider(GeminiConfig{
		BaseURL:    srv.URL,
		APIKey:     "gem-test-key",
		HTTPClient: srv.Client(),
	})

	if prov.Protocol() != "gemini" {
		t.Fatalf("expected protocol gemini, got %q", prov.Protocol())
	}

	req := GenerateRequest{
		Model:           "gemini-2.5-pro",
		ReasoningEffort: "high",
		MaxTokens:       2048,
		Messages: []openai.ChatCompletionMessageParamUnion{
			openai.SystemMessage("Be concise."),
			openai.UserMessage("Read README.md"),
		},
		Tools: []tools.Tool{
			stubTool{
				name: "read_file",
				desc: "Read file contents",
				params: map[string]any{
					"type":                 "object",
					"additionalProperties": false,
					"properties": map[string]any{
						"path": map[string]any{"type": "string"},
					},
				},
			},
		},
	}

	// 1. Test non-streaming Generate
	unaryResp, err := prov.Generate(context.Background(), req)
	if err != nil {
		t.Fatalf("Gemini Generate failed: %v", err)
	}
	if capturedPath != "/v1beta/models/gemini-2.5-pro:generateContent" {
		t.Fatalf("unexpected unary path: %q", capturedPath)
	}
	if capturedAPIKey != "gem-test-key" {
		t.Fatalf("unexpected api key header: %q", capturedAPIKey)
	}
	if unaryResp.Content != "Direct answer" || unaryResp.ReasoningContent != "Internal thought" {
		t.Fatalf("unexpected unary response: %+v", unaryResp)
	}
	if unaryResp.Usage.ReasoningTokens != 5 || unaryResp.Usage.TotalTokens != 35 {
		t.Fatalf("unexpected unary usage: %+v", unaryResp.Usage)
	}

	// Verify additionalProperties was sanitized out of tool parameters.
	toolsArr := capturedBody["tools"].([]any)
	decls := toolsArr[0].(map[string]any)["functionDeclarations"].([]any)
	params := decls[0].(map[string]any)["parameters"].(map[string]any)
	if _, exists := params["additionalProperties"]; exists {
		t.Fatalf("expected additionalProperties to be stripped for Gemini, got %#v", params)
	}

	// 2. Test streaming GenerateStream
	var deltas []string
	streamResp, err := prov.GenerateStream(context.Background(), req, func(delta string) error {
		deltas = append(deltas, delta)
		return nil
	})
	if err != nil {
		t.Fatalf("Gemini GenerateStream failed: %v", err)
	}
	if capturedPath != "/v1beta/models/gemini-2.5-pro:streamGenerateContent" || capturedQuery != "alt=sse" {
		t.Fatalf("unexpected stream endpoint: %s?%s", capturedPath, capturedQuery)
	}
	if strings.Join(deltas, "") != "Part 1 Part 2" {
		t.Fatalf("unexpected stream deltas: %#v", deltas)
	}
	if streamResp.ReasoningContent != "Thinking through options..." {
		t.Fatalf("unexpected stream reasoning: %q", streamResp.ReasoningContent)
	}
	if len(streamResp.ToolCalls) != 1 || streamResp.ToolCalls[0].Name != "read_file" || streamResp.ToolCalls[0].Arguments != `{"path":"README.md"}` {
		t.Fatalf("unexpected stream tool calls: %+v", streamResp.ToolCalls)
	}
	if streamResp.Usage.PromptTokens != 40 || streamResp.Usage.CompletionTokens != 15 || streamResp.Usage.ReasoningTokens != 12 || streamResp.Usage.TotalTokens != 67 {
		t.Fatalf("unexpected stream usage: %+v", streamResp.Usage)
	}
}

func TestRetryProvider_429RetryAfterAnd5xxRecovery(t *testing.T) {
	var attempts int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		n := atomic.AddInt32(&attempts, 1)
		switch n {
		case 1:
			w.Header().Set("Retry-After", "2")
			w.WriteHeader(http.StatusTooManyRequests)
			_, _ = w.Write([]byte(`{"error":{"type":"rate_limit_error","message":"slow down"}}`))
		case 2:
			w.WriteHeader(http.StatusServiceUnavailable)
			_, _ = w.Write([]byte(`{"error":{"type":"api_error","message":"temporarily unavailable"}}`))
		default:
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"id":"msg_ok","type":"message","role":"assistant","content":[{"type":"text","text":"recovered"}],"usage":{"input_tokens":5,"output_tokens":3}}`))
		}
	}))
	defer srv.Close()

	var recordedSleeps []time.Duration
	policy := RetryPolicy{
		MaxRetries: 3,
		BaseDelay:  100 * time.Millisecond,
		MaxDelay:   10 * time.Second,
		Sleep: func(_ context.Context, d time.Duration) error {
			recordedSleeps = append(recordedSleeps, d)
			return nil
		},
		RandFloat64: func() float64 { return 0.5 },
	}

	prov := NewRetryProvider(
		NewAnthropicProvider(AnthropicConfig{BaseURL: srv.URL, APIKey: "k", HTTPClient: srv.Client()}),
		policy,
	)

	resp, err := prov.Generate(context.Background(), GenerateRequest{
		Model:    "claude-sonnet-4-20250514",
		Messages: []openai.ChatCompletionMessageParamUnion{openai.UserMessage("hello")},
	})
	if err != nil {
		t.Fatalf("expected recovery after retries, got %v", err)
	}
	if resp.Content != "recovered" {
		t.Fatalf("unexpected content: %q", resp.Content)
	}
	if got := atomic.LoadInt32(&attempts); got != 3 {
		t.Fatalf("expected 3 attempts, got %d", got)
	}
	if len(recordedSleeps) != 2 {
		t.Fatalf("expected 2 backoff sleeps, got %d", len(recordedSleeps))
	}
	if recordedSleeps[0] != 2*time.Second {
		t.Fatalf("expected first sleep to respect Retry-After=2s, got %v", recordedSleeps[0])
	}
}

func TestRetryProvider_FailFastOnClient4xx(t *testing.T) {
	for _, statusCode := range []int{http.StatusBadRequest, http.StatusUnauthorized, http.StatusForbidden} {
		t.Run(fmt.Sprintf("status_%d", statusCode), func(t *testing.T) {
			var attempts int32
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				atomic.AddInt32(&attempts, 1)
				w.WriteHeader(statusCode)
				_, _ = w.Write([]byte(`{"error":{"message":"client error"}}`))
			}))
			defer srv.Close()

			prov := NewRetryProvider(
				NewGeminiProvider(GeminiConfig{BaseURL: srv.URL, APIKey: "bad", HTTPClient: srv.Client()}),
				RetryPolicy{
					MaxRetries: 3,
					BaseDelay:  time.Millisecond,
					Sleep:      func(_ context.Context, _ time.Duration) error { return nil },
				},
			)

			_, err := prov.Generate(context.Background(), GenerateRequest{
				Model:    "gemini-2.5-pro",
				Messages: []openai.ChatCompletionMessageParamUnion{openai.UserMessage("hi")},
			})
			if err == nil {
				t.Fatalf("expected error for HTTP %d", statusCode)
			}
			if got := atomic.LoadInt32(&attempts); got != 1 {
				t.Fatalf("expected fail-fast (1 attempt) for HTTP %d, got %d", statusCode, got)
			}
		})
	}
}

func TestClassifyTransientError_NetworkAndContext(t *testing.T) {
	if retryable, _ := ClassifyTransientError(io.EOF); !retryable {
		t.Fatal("expected io.EOF to be retryable")
	}
	if retryable, _ := ClassifyTransientError(io.ErrUnexpectedEOF); !retryable {
		t.Fatal("expected io.ErrUnexpectedEOF to be retryable")
	}
	if retryable, _ := ClassifyTransientError(&net.OpError{Op: "read", Err: errors.New("connection reset by peer")}); !retryable {
		t.Fatal("expected net.OpError to be retryable")
	}
	if retryable, _ := ClassifyTransientError(context.Canceled); retryable {
		t.Fatal("expected context.Canceled to fail fast")
	}
	if retryable, _ := ClassifyTransientError(context.DeadlineExceeded); retryable {
		t.Fatal("expected context.DeadlineExceeded to fail fast")
	}
}

func TestNewProvider_FactorySelection(t *testing.T) {
	tests := []struct {
		name         string
		cfg          FactoryConfig
		wantProtocol string
		wantErr      bool
	}{
		{name: "explicit anthropic", cfg: FactoryConfig{APIType: "anthropic"}, wantProtocol: "anthropic"},
		{name: "explicit gemini", cfg: FactoryConfig{APIType: "gemini"}, wantProtocol: "gemini"},
		{name: "explicit chat", cfg: FactoryConfig{APIType: "chat"}, wantProtocol: "chat"},
		{name: "explicit responses", cfg: FactoryConfig{APIType: "responses"}, wantProtocol: "responses"},
		{name: "explicit openai", cfg: FactoryConfig{APIType: "openai"}, wantProtocol: "auto"},
		{name: "auto detects anthropic", cfg: FactoryConfig{APIType: "auto", BaseURL: "https://api.anthropic.com"}, wantProtocol: "anthropic"},
		{name: "auto detects gemini", cfg: FactoryConfig{APIType: "auto", BaseURL: "https://generativelanguage.googleapis.com"}, wantProtocol: "gemini"},
		{name: "auto local", cfg: FactoryConfig{APIType: "auto", BaseURL: "http://localhost:11434/v1", IsLocal: true}, wantProtocol: "chat"},
		{name: "unsupported", cfg: FactoryConfig{APIType: "bedrock"}, wantErr: true},
	}

	for _, tc := range tests {
		t.Run(tc.name, func(t *testing.T) {
			prov, err := NewProvider(tc.cfg)
			if tc.wantErr {
				if err == nil {
					t.Fatal("expected error, got nil")
				}
				return
			}
			if err != nil {
				t.Fatalf("unexpected error: %v", err)
			}
			if prov.Protocol() != tc.wantProtocol {
				t.Fatalf("expected protocol %q, got %q", tc.wantProtocol, prov.Protocol())
			}
		})
	}
}
