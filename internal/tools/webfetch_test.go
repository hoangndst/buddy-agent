package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWebFetchMetadata(t *testing.T) {
	tool := NewWebFetchTool()
	if tool.Name() != "web_fetch" {
		t.Errorf("Name() = %q, want web_fetch", tool.Name())
	}
	if !tool.ReadOnly() {
		t.Error("ReadOnly() = false, want true")
	}
	var _ Tool = tool
}

func TestWebFetchBlocksSSRFAndSchemes(t *testing.T) {
	tool := NewWebFetchTool()
	blockedURLs := []string{
		"http://127.0.0.1:8080/secret",
		"http://[::1]:8080/secret",
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.1/",
		"http://172.16.0.1/",
		"http://192.168.1.1/",
		"http://0.0.0.0/",
		"http://0.1.2.3/",
		"http://[fc00::1]/",
		"http://[fe80::1]/",
		"http://[64:ff9b::a9fe:a9fe]/",
		"http://[100::1]/",
		"http://224.0.0.1/",
		"http://100.64.0.1/",
		"http://198.18.0.1/",
		"http://255.255.255.255/",
		"http://[::ffff:127.0.0.1]/",
		"file:///etc/passwd",
		"ftp://example.com/file",
		"javascript:alert(1)",
		"",
		"http:///no-host",
	}

	for _, rawURL := range blockedURLs {
		args, _ := json.Marshal(map[string]any{"url": rawURL})
		_, err := tool.Execute(context.Background(), args)
		if err == nil {
			t.Errorf("expected error for blocked URL %q, got nil", rawURL)
		}
	}
}

func TestWebFetchStripsHTMLAndTruncates(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!DOCTYPE html>
<html>
<head>
  <title>Test Page</title>
  <style>body { color: red; }</style>
  <script>console.log("secret > not text");</script>
</head>
<body>
  <!-- hidden comment -->
  <h1>Hello &amp; Welcome</h1>
  <p>First paragraph with <a href="https://example.com" data-x="a>b">a link</a>.</p>
  <noscript>Enable JS</noscript>
  <p>Second paragraph.</p>
</body>
</html>`))
	}))
	defer srv.Close()

	tool := &WebFetchTool{allowLoopback: true}
	args, _ := json.Marshal(map[string]any{"url": srv.URL})
	out, err := tool.Execute(context.Background(), args)
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}

	for _, want := range []string{"Test Page", "Hello & Welcome", "First paragraph with a link", "Second paragraph."} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	for _, unwanted := range []string{"<script", "console.log", "color: red", "hidden comment", "Enable JS", "<h1>"} {
		if strings.Contains(out, unwanted) {
			t.Errorf("output should not contain %q:\n%s", unwanted, out)
		}
	}

	// Verify max_chars truncation.
	args, _ = json.Marshal(map[string]any{"url": srv.URL, "max_chars": 20})
	shortOut, err := tool.Execute(context.Background(), args)
	if err != nil {
		t.Fatalf("Execute truncated failed: %v", err)
	}
	if !strings.Contains(shortOut, "[truncated]") {
		t.Errorf("expected truncation marker in %q", shortOut)
	}
}

func TestWebFetchBlocksRedirectToMetadata(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
	}))
	defer srv.Close()

	tool := &WebFetchTool{allowLoopback: true}
	args, _ := json.Marshal(map[string]any{"url": srv.URL})
	_, err := tool.Execute(context.Background(), args)
	if err == nil {
		t.Fatal("expected redirect to 169.254.169.254 to be blocked")
	}
	if !strings.Contains(err.Error(), "blocked") {
		t.Errorf("expected blocked error, got: %v", err)
	}
}

func TestWebFetchBoundsBodySize(t *testing.T) {
	oversized := strings.Repeat("a", webFetchMaxBodyBytes+1024)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "text/plain")
		_, _ = w.Write([]byte(oversized))
	}))
	defer srv.Close()

	tool := &WebFetchTool{allowLoopback: true}
	args, _ := json.Marshal(map[string]any{"url": srv.URL, "max_chars": 32000})
	out, err := tool.Execute(context.Background(), args)
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	if !strings.Contains(out, "[truncated]") {
		t.Errorf("expected [truncated] marker for oversized response")
	}
}
