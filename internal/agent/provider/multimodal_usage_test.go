package provider

import (
	"bytes"
	"context"
	"encoding/base64"
	"encoding/json"
	"image"
	"image/color"
	"image/gif"
	"image/jpeg"
	"image/png"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/openai/openai-go"
	"github.com/openai/openai-go/option"
)

func makeTestPNGBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func makeTestJPEGBytes(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{G: 255, A: 255})
	var buf bytes.Buffer
	if err := jpeg.Encode(&buf, img, nil); err != nil {
		t.Fatalf("encode jpeg: %v", err)
	}
	return buf.Bytes()
}

func makeTestGIFBytes(t *testing.T) []byte {
	t.Helper()
	pal := color.Palette{color.Black, color.White}
	img := image.NewPaletted(image.Rect(0, 0, 2, 2), pal)
	var buf bytes.Buffer
	if err := gif.Encode(&buf, img, nil); err != nil {
		t.Fatalf("encode gif: %v", err)
	}
	return buf.Bytes()
}

func makeTestWEBPBytes() []byte {
	// Minimal RIFF/WEBP header recognized by http.DetectContentType.
	return []byte("RIFF\x1a\x00\x00\x00WEBPVP8 \x0e\x00\x00\x00\x30\x01\x00\x9d\x01\x2a\x01\x00\x01\x00\x02\x00\x34\x25")
}

func TestLoadImageAttachment_ValidTypes(t *testing.T) {
	ws := t.TempDir()
	cases := []struct {
		name     string
		filename string
		data     []byte
		wantMIME string
	}{
		{name: "png", filename: "sub/shot.png", data: makeTestPNGBytes(t), wantMIME: "image/png"},
		{name: "jpeg", filename: "photo.jpg", data: makeTestJPEGBytes(t), wantMIME: "image/jpeg"},
		{name: "gif", filename: "anim.gif", data: makeTestGIFBytes(t), wantMIME: "image/gif"},
		{name: "webp", filename: "pic.webp", data: makeTestWEBPBytes(), wantMIME: "image/webp"},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			fullPath := filepath.Join(ws, tc.filename)
			if err := os.MkdirAll(filepath.Dir(fullPath), 0o755); err != nil {
				t.Fatalf("mkdir: %v", err)
			}
			if err := os.WriteFile(fullPath, tc.data, 0o600); err != nil {
				t.Fatalf("write: %v", err)
			}

			part, err := LoadImageAttachment(ws, tc.filename)
			if err != nil {
				t.Fatalf("LoadImageAttachment failed: %v", err)
			}
			if part.MIMEType != tc.wantMIME {
				t.Fatalf("MIME = %q, want %q", part.MIMEType, tc.wantMIME)
			}
			if part.Filename != filepath.Base(tc.filename) {
				t.Fatalf("Filename = %q, want %q", part.Filename, filepath.Base(tc.filename))
			}
			wantB64 := base64.StdEncoding.EncodeToString(tc.data)
			if part.Base64Data != wantB64 {
				t.Fatalf("base64 mismatch")
			}
			if wantURI := "data:" + tc.wantMIME + ";base64," + wantB64; part.DataURI() != wantURI {
				t.Fatalf("DataURI = %q, want %q", part.DataURI(), wantURI)
			}
		})
	}
}

func TestLoadImageAttachment_ConfinementAndValidation(t *testing.T) {
	ws := t.TempDir()
	outside := t.TempDir()
	outsideImg := filepath.Join(outside, "secret.png")
	if err := os.WriteFile(outsideImg, makeTestPNGBytes(t), 0o600); err != nil {
		t.Fatalf("write outside image: %v", err)
	}

	// Symlink escaping workspace.
	escapeLink := filepath.Join(ws, "escape.png")
	if err := os.Symlink(outsideImg, escapeLink); err != nil {
		t.Fatalf("symlink: %v", err)
	}
	if _, err := LoadImageAttachment(ws, "escape.png"); err == nil {
		t.Fatal("expected error for symlink escaping workspace")
	}

	// Traversal path.
	if _, err := LoadImageAttachment(ws, "../secret.png"); err == nil {
		t.Fatal("expected error for path traversal")
	}

	// Absolute path.
	if _, err := LoadImageAttachment(ws, outsideImg); err == nil {
		t.Fatal("expected error for absolute path")
	}

	// Unsupported MIME type disguised with .png extension.
	fakePNG := filepath.Join(ws, "fake.png")
	if err := os.WriteFile(fakePNG, []byte("not an image at all"), 0o600); err != nil {
		t.Fatalf("write fake png: %v", err)
	}
	if _, err := LoadImageAttachment(ws, "fake.png"); err == nil {
		t.Fatal("expected error for unsupported MIME type")
	}

	// Empty file.
	emptyPNG := filepath.Join(ws, "empty.png")
	if err := os.WriteFile(emptyPNG, nil, 0o600); err != nil {
		t.Fatalf("write empty png: %v", err)
	}
	if _, err := LoadImageAttachment(ws, "empty.png"); err == nil {
		t.Fatal("expected error for empty image")
	}

	// Oversized file (> MaxImageBytes).
	bigPath := filepath.Join(ws, "big.png")
	f, err := os.Create(bigPath)
	if err != nil {
		t.Fatalf("create big file: %v", err)
	}
	pngHeader := makeTestPNGBytes(t)
	if _, err := f.Write(pngHeader); err != nil {
		t.Fatalf("write header: %v", err)
	}
	if err := f.Truncate(MaxImageBytes + 1); err != nil {
		t.Fatalf("truncate: %v", err)
	}
	_ = f.Close()
	if _, err := LoadImageAttachment(ws, "big.png"); err == nil {
		t.Fatal("expected error for oversized image")
	}

	// Directory path.
	dirPath := filepath.Join(ws, "dir.png")
	if err := os.Mkdir(dirPath, 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	if _, err := LoadImageAttachment(ws, "dir.png"); err == nil {
		t.Fatal("expected error for directory")
	}
}

func TestChatCompletionsProvider_ImageAndUsage(t *testing.T) {
	var capturedBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &capturedBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id": "chatcmpl_1",
			"object": "chat.completion",
			"created": 1,
			"model": "gpt-4o",
			"choices": [{
				"index": 0,
				"finish_reason": "stop",
				"message": {"role": "assistant", "content": "I see a red pixel."}
			}],
			"usage": {
				"prompt_tokens": 120,
				"completion_tokens": 30,
				"total_tokens": 150,
				"prompt_tokens_details": {"cached_tokens": 80},
				"completion_tokens_details": {"reasoning_tokens": 12}
			}
		}`))
	}))
	defer srv.Close()

	client := openai.NewClient(option.WithAPIKey("test"), option.WithBaseURL(srv.URL+"/v1"))
	prov := NewChatCompletionsProvider(&client)
	img := ImagePart{
		MIMEType:   "image/png",
		Base64Data: base64.StdEncoding.EncodeToString(makeTestPNGBytes(t)),
		Filename:   "dot.png",
	}

	resp, err := prov.Generate(context.Background(), GenerateRequest{
		Model:         "gpt-4o",
		Messages:      []openai.ChatCompletionMessageParamUnion{openai.UserMessage("What is this?")},
		PendingImages: []ImagePart{img},
	})
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}
	if resp.Usage.CacheReadTokens != 80 {
		t.Fatalf("CacheReadTokens = %d, want 80", resp.Usage.CacheReadTokens)
	}
	if resp.Usage.ReasoningTokens != 12 {
		t.Fatalf("ReasoningTokens = %d, want 12", resp.Usage.ReasoningTokens)
	}

	msgs, ok := capturedBody["messages"].([]any)
	if !ok || len(msgs) != 1 {
		t.Fatalf("unexpected messages: %#v", capturedBody["messages"])
	}
	userMsg := msgs[0].(map[string]any)
	parts, ok := userMsg["content"].([]any)
	if !ok || len(parts) != 2 {
		t.Fatalf("expected 2 multimodal content parts, got %#v", userMsg["content"])
	}
	if parts[0].(map[string]any)["type"] != "text" {
		t.Fatalf("first part should be text, got %#v", parts[0])
	}
	imgPart := parts[1].(map[string]any)
	if imgPart["type"] != "image_url" {
		t.Fatalf("second part should be image_url, got %#v", imgPart)
	}
	urlObj := imgPart["image_url"].(map[string]any)
	if urlObj["url"] != img.DataURI() {
		t.Fatalf("image_url.url = %v, want %v", urlObj["url"], img.DataURI())
	}
}

func TestResponsesProvider_ImageAndUsage(t *testing.T) {
	var capturedBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &capturedBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id": "resp_1",
			"object": "response",
			"created_at": 1,
			"status": "completed",
			"model": "gpt-5",
			"output": [{
				"id": "msg_1",
				"type": "message",
				"role": "assistant",
				"status": "completed",
				"content": [{"type": "output_text", "text": "A tiny PNG.", "annotations": []}]
			}],
			"usage": {
				"input_tokens": 200,
				"output_tokens": 50,
				"total_tokens": 250,
				"input_tokens_details": {"cached_tokens": 110},
				"output_tokens_details": {"reasoning_tokens": 22}
			}
		}`))
	}))
	defer srv.Close()

	client := openai.NewClient(option.WithAPIKey("test"), option.WithBaseURL(srv.URL+"/v1"))
	prov := NewResponsesProvider(&client)
	img := ImagePart{
		MIMEType:   "image/png",
		Base64Data: base64.StdEncoding.EncodeToString(makeTestPNGBytes(t)),
		Filename:   "dot.png",
	}

	resp, err := prov.Generate(context.Background(), GenerateRequest{
		Model:         "gpt-5",
		Messages:      []openai.ChatCompletionMessageParamUnion{openai.UserMessage("Describe this")},
		PendingImages: []ImagePart{img},
	})
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}
	if resp.Usage.CacheReadTokens != 110 {
		t.Fatalf("CacheReadTokens = %d, want 110", resp.Usage.CacheReadTokens)
	}
	if resp.Usage.ReasoningTokens != 22 {
		t.Fatalf("ReasoningTokens = %d, want 22", resp.Usage.ReasoningTokens)
	}

	input, ok := capturedBody["input"].([]any)
	if !ok || len(input) != 1 {
		t.Fatalf("unexpected input: %#v", capturedBody["input"])
	}
	msg := input[0].(map[string]any)
	content, ok := msg["content"].([]any)
	if !ok || len(content) != 2 {
		t.Fatalf("expected 2 content parts, got %#v", msg["content"])
	}
	if content[0].(map[string]any)["type"] != "input_text" {
		t.Fatalf("first part should be input_text, got %#v", content[0])
	}
	imgPart := content[1].(map[string]any)
	if imgPart["type"] != "input_image" {
		t.Fatalf("second part should be input_image, got %#v", imgPart)
	}
	if imgPart["image_url"] != img.DataURI() {
		t.Fatalf("image_url = %v, want %v", imgPart["image_url"], img.DataURI())
	}
}

func TestAnthropicProvider_ImageAndUsage(t *testing.T) {
	var capturedBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &capturedBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"id": "msg_1",
			"type": "message",
			"role": "assistant",
			"content": [{"type": "text", "text": "Looks red."}],
			"stop_reason": "end_turn",
			"usage": {
				"input_tokens": 100,
				"cache_creation_input_tokens": 25,
				"cache_read_input_tokens": 60,
				"output_tokens": 15
			}
		}`))
	}))
	defer srv.Close()

	prov := NewAnthropicProvider(AnthropicConfig{
		BaseURL:    srv.URL,
		APIKey:     "sk-ant-test",
		HTTPClient: srv.Client(),
	})
	img := ImagePart{
		MIMEType:   "image/png",
		Base64Data: base64.StdEncoding.EncodeToString(makeTestPNGBytes(t)),
		Filename:   "dot.png",
	}

	resp, err := prov.Generate(context.Background(), GenerateRequest{
		Model:         "claude-sonnet-4-20250514",
		Messages:      []openai.ChatCompletionMessageParamUnion{openai.UserMessage("Check image")},
		PendingImages: []ImagePart{img},
	})
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}
	if resp.Usage.CacheReadTokens != 60 {
		t.Fatalf("CacheReadTokens = %d, want 60", resp.Usage.CacheReadTokens)
	}
	if resp.Usage.CacheWriteTokens != 25 {
		t.Fatalf("CacheWriteTokens = %d, want 25", resp.Usage.CacheWriteTokens)
	}

	msgs := capturedBody["messages"].([]any)
	blocks := msgs[0].(map[string]any)["content"].([]any)
	if len(blocks) != 2 {
		t.Fatalf("expected 2 content blocks, got %#v", blocks)
	}
	imgBlock := blocks[1].(map[string]any)
	if imgBlock["type"] != "image" {
		t.Fatalf("expected image block, got %#v", imgBlock)
	}
	src := imgBlock["source"].(map[string]any)
	if src["type"] != "base64" || src["media_type"] != "image/png" || src["data"] != img.Base64Data {
		t.Fatalf("unexpected image source: %#v", src)
	}
}

func TestAnthropicProvider_StreamCacheUsage(t *testing.T) {
	sse := strings.Join([]string{
		`event: message_start`,
		`data: {"type":"message_start","message":{"usage":{"input_tokens":50,"cache_creation_input_tokens":15,"cache_read_input_tokens":40}}}`,
		``,
		`event: content_block_delta`,
		`data: {"type":"content_block_delta","index":0,"delta":{"type":"text_delta","text":"hi"}}`,
		``,
		`event: message_delta`,
		`data: {"type":"message_delta","usage":{"output_tokens":5}}`,
		``,
		`event: message_stop`,
		`data: {"type":"message_stop"}`,
		``,
	}, "\n")

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/event-stream")
		_, _ = w.Write([]byte(sse))
	}))
	defer srv.Close()

	prov := NewAnthropicProvider(AnthropicConfig{BaseURL: srv.URL, APIKey: "k", HTTPClient: srv.Client()})
	resp, err := prov.GenerateStream(context.Background(), GenerateRequest{
		Model:    "claude-sonnet-4-20250514",
		Messages: []openai.ChatCompletionMessageParamUnion{openai.UserMessage("hi")},
	}, nil)
	if err != nil {
		t.Fatalf("GenerateStream failed: %v", err)
	}
	if resp.Usage.CacheReadTokens != 40 || resp.Usage.CacheWriteTokens != 15 {
		t.Fatalf("unexpected cache usage: %+v", resp.Usage)
	}
}

func TestGeminiProvider_ImageAndUsage(t *testing.T) {
	var capturedBody map[string]any
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		_ = json.Unmarshal(raw, &capturedBody)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"candidates": [{
				"content": {"role": "model", "parts": [{"text": "Tiny red PNG."}]},
				"finishReason": "STOP"
			}],
			"usageMetadata": {
				"promptTokenCount": 90,
				"candidatesTokenCount": 20,
				"cachedContentTokenCount": 45,
				"thoughtsTokenCount": 18,
				"totalTokenCount": 128
			}
		}`))
	}))
	defer srv.Close()

	prov := NewGeminiProvider(GeminiConfig{
		BaseURL:    srv.URL,
		APIKey:     "gem-key",
		HTTPClient: srv.Client(),
	})
	img := ImagePart{
		MIMEType:   "image/png",
		Base64Data: base64.StdEncoding.EncodeToString(makeTestPNGBytes(t)),
		Filename:   "dot.png",
	}

	resp, err := prov.Generate(context.Background(), GenerateRequest{
		Model:         "gemini-2.5-pro",
		Messages:      []openai.ChatCompletionMessageParamUnion{openai.UserMessage("Inspect")},
		PendingImages: []ImagePart{img},
	})
	if err != nil {
		t.Fatalf("Generate failed: %v", err)
	}
	if resp.Usage.CacheReadTokens != 45 {
		t.Fatalf("CacheReadTokens = %d, want 45", resp.Usage.CacheReadTokens)
	}
	if resp.Usage.ReasoningTokens != 18 {
		t.Fatalf("ReasoningTokens = %d, want 18", resp.Usage.ReasoningTokens)
	}

	contents := capturedBody["contents"].([]any)
	parts := contents[0].(map[string]any)["parts"].([]any)
	if len(parts) != 2 {
		t.Fatalf("expected 2 gemini parts, got %#v", parts)
	}
	inline := parts[1].(map[string]any)["inlineData"].(map[string]any)
	if inline["mimeType"] != "image/png" || inline["data"] != img.Base64Data {
		t.Fatalf("unexpected inlineData: %#v", inline)
	}
}
