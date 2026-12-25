package provider

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/openai/openai-go"
)

func TestAnthropic_ThinkingSignaturePreservedAndReplayed(t *testing.T) {
	var capturedBody map[string]any
	callCount := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		callCount++
		if callCount == 2 {
			_ = json.Unmarshal(raw, &capturedBody)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id": "msg_1",
			"type": "message",
			"role": "assistant",
			"content": [
				{"type": "thinking", "thinking": "deep thoughts", "signature": "sig_abc"},
				{"type": "tool_use", "id": "toolu_42", "name": "read_file", "input": {"path": "a.go"}}
			],
			"stop_reason": "tool_use",
			"usage": {"input_tokens": 10, "output_tokens": 5}
		}`))
	}))
	defer srv.Close()

	prov := NewAnthropicProvider(AnthropicConfig{BaseURL: srv.URL, APIKey: "k"})
	resp, err := prov.Generate(context.Background(), GenerateRequest{
		Model:    "claude-sonnet-4-20250514",
		Messages: []openai.ChatCompletionMessageParamUnion{openai.UserMessage("hi")},
	})
	if err != nil {
		t.Fatalf("Generate error: %v", err)
	}
	if len(resp.ThinkingBlocks) != 1 || resp.ThinkingBlocks[0].Signature != "sig_abc" || resp.ThinkingBlocks[0].Thinking != "deep thoughts" {
		t.Fatalf("unexpected ThinkingBlocks: %+v", resp.ThinkingBlocks)
	}

	// Replay on turn 2 with ThinkingBlocksByToolCall.
	asstMsg := resp.ToChatMessage().ToParam()
	_, err = prov.Generate(context.Background(), GenerateRequest{
		Model: "claude-sonnet-4-20250514",
		Messages: []openai.ChatCompletionMessageParamUnion{
			openai.UserMessage("hi"),
			asstMsg,
			openai.ToolMessage("file body", "toolu_42"),
		},
		ThinkingBlocksByToolCall: map[string][]ThinkingBlock{
			"toolu_42": resp.ThinkingBlocks,
		},
	})
	if err != nil {
		t.Fatalf("turn 2 Generate error: %v", err)
	}

	msgs, _ := capturedBody["messages"].([]any)
	foundSig := false
	for _, m := range msgs {
		mm, _ := m.(map[string]any)
		if mm["role"] != "assistant" {
			continue
		}
		blocks, _ := mm["content"].([]any)
		if len(blocks) == 0 {
			continue
		}
		first, _ := blocks[0].(map[string]any)
		if first["type"] == "thinking" && first["signature"] == "sig_abc" && first["thinking"] == "deep thoughts" {
			foundSig = true
		}
	}
	if !foundSig {
		t.Fatalf("expected thinking block with signature replayed first in assistant message, body=%+v", capturedBody)
	}
}

func TestAnthropic_StreamSignatureDeltaCaptured(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(strings.Join([]string{
			`event: message_start`,
			`data: {"type":"message_start","message":{"usage":{"input_tokens":5}}}`,
			``,
			`event: content_block_start`,
			`data: {"type":"content_block_start","index":0,"content_block":{"type":"thinking","thinking":""}}`,
			``,
			`event: content_block_delta`,
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"thinking_delta","thinking":"plan..."}}`,
			``,
			`event: content_block_delta`,
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"sig_part1_"}}`,
			``,
			`event: content_block_delta`,
			`data: {"type":"content_block_delta","index":0,"delta":{"type":"signature_delta","signature":"part2"}}`,
			``,
			`event: message_delta`,
			`data: {"type":"message_delta","usage":{"output_tokens":3}}`,
			``,
			`event: message_stop`,
			`data: {"type":"message_stop"}`,
			``,
		}, "\n")))
	}))
	defer srv.Close()

	prov := NewAnthropicProvider(AnthropicConfig{BaseURL: srv.URL, APIKey: "k"})
	resp, err := prov.GenerateStreamWithCallbacks(context.Background(), GenerateRequest{
		Model:    "claude-sonnet-4-20250514",
		Messages: []openai.ChatCompletionMessageParamUnion{openai.UserMessage("hi")},
	}, StreamCallbacks{})
	if err != nil {
		t.Fatalf("GenerateStreamWithCallbacks error: %v", err)
	}
	if len(resp.ThinkingBlocks) != 1 || resp.ThinkingBlocks[0].Thinking != "plan..." || resp.ThinkingBlocks[0].Signature != "sig_part1_part2" {
		t.Fatalf("unexpected streamed ThinkingBlocks: %+v", resp.ThinkingBlocks)
	}
}

func TestGemini_ThoughtSignaturePreservedAndReplayed(t *testing.T) {
	var capturedBody map[string]any
	callCount := 0
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		callCount++
		if callCount == 2 {
			_ = json.Unmarshal(raw, &capturedBody)
		}
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"candidates": [{
				"content": {
					"role": "model",
					"parts": [
						{"text": "thinking step", "thought": true, "thoughtSignature": "gem_thought_sig"},
						{"functionCall": {"id": "fc_1", "name": "read_file", "args": {"path": "main.go"}}, "thoughtSignature": "gem_fc_sig"}
					]
				}
			}],
			"usageMetadata": {"promptTokenCount": 12, "candidatesTokenCount": 6, "totalTokenCount": 18}
		}`))
	}))
	defer srv.Close()

	prov := NewGeminiProvider(GeminiConfig{BaseURL: srv.URL, APIKey: "k"})
	resp, err := prov.Generate(context.Background(), GenerateRequest{
		Model:    "gemini-2.5-pro",
		Messages: []openai.ChatCompletionMessageParamUnion{openai.UserMessage("hi")},
	})
	if err != nil {
		t.Fatalf("Generate error: %v", err)
	}
	if len(resp.ThinkingBlocks) != 1 || resp.ThinkingBlocks[0].Signature != "gem_thought_sig" {
		t.Fatalf("expected thought signature in ThinkingBlocks, got %+v", resp.ThinkingBlocks)
	}
	if len(resp.ToolCalls) != 1 || resp.ToolCalls[0].ThoughtSignature != "gem_fc_sig" {
		t.Fatalf("expected thoughtSignature on ToolCall, got %+v", resp.ToolCalls)
	}

	asstMsg := resp.ToChatMessage().ToParam()
	_, err = prov.Generate(context.Background(), GenerateRequest{
		Model: "gemini-2.5-pro",
		Messages: []openai.ChatCompletionMessageParamUnion{
			openai.UserMessage("hi"),
			asstMsg,
			openai.ToolMessage("package main", "fc_1"),
		},
		ThoughtSignaturesByToolCall: map[string]string{
			"fc_1": resp.ToolCalls[0].ThoughtSignature,
		},
	})
	if err != nil {
		t.Fatalf("turn 2 Generate error: %v", err)
	}

	contents, _ := capturedBody["contents"].([]any)
	found := false
	for _, c := range contents {
		cm, _ := c.(map[string]any)
		if cm["role"] != "model" {
			continue
		}
		parts, _ := cm["parts"].([]any)
		for _, p := range parts {
			pm, _ := p.(map[string]any)
			if pm["functionCall"] != nil && pm["thoughtSignature"] == "gem_fc_sig" {
				found = true
			}
		}
	}
	if !found {
		t.Fatalf("expected thoughtSignature replayed on Gemini functionCall part, body=%+v", capturedBody)
	}
}
