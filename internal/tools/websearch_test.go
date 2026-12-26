package tools

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func TestWebSearchMetadata(t *testing.T) {
	tool := NewWebSearchTool()
	if tool.Name() != "web_search" {
		t.Errorf("Name() = %q, want web_search", tool.Name())
	}
	if !tool.ReadOnly() {
		t.Error("ReadOnly() = false, want true")
	}
	var _ Tool = tool
}

func TestWebSearchParsesDuckDuckGoLiteAndRespectsMaxResults(t *testing.T) {
	var gotQuery string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotQuery = r.URL.Query().Get("q")
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte(`<!DOCTYPE html>
<html>
<body>
<table>
  <tr>
    <td>1.&nbsp;</td>
    <td><a rel="nofollow" href="//duckduckgo.com/l/?uddg=https%3A%2F%2Fgo.dev%2Fdoc%2F&amp;rut=abc" class='result-link'>Go <b>Documentation</b> &amp; Guides</a></td>
  </tr>
  <tr>
    <td>&nbsp;</td>
    <td class='result-snippet'>Official <b>Go</b> language documentation and tutorials.</td>
  </tr>
  <tr>
    <td>2.&nbsp;</td>
    <td><a class="result-link other" href="https://pkg.go.dev/net/http">net/http package</a></td>
  </tr>
  <tr>
    <td>&nbsp;</td>
    <td class="result-snippet">Package http provides HTTP client and server implementations.</td>
  </tr>
  <tr>
    <td>3.&nbsp;</td>
    <td><a href="https://example.com/three" class="result-link">Third Result</a></td>
  </tr>
  <tr>
    <td>&nbsp;</td>
    <td class="result-snippet">Snippet three.</td>
  </tr>
</table>
</body>
</html>`))
	}))
	defer srv.Close()

	tool := NewWebSearchTool(
		WithEndpoint(srv.URL),
		WithAllowLoopbackForTest(true),
	)

	args, _ := json.Marshal(map[string]any{"query": "golang http", "max_results": 2})
	out, err := tool.Execute(context.Background(), args)
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	if gotQuery != "golang http" {
		t.Errorf("query param = %q, want %q", gotQuery, "golang http")
	}

	for _, want := range []string{
		`Search results for "golang http" (2):`,
		"1. Go Documentation & Guides",
		"URL: https://go.dev/doc/",
		"Official Go language documentation and tutorials.",
		"2. net/http package",
		"URL: https://pkg.go.dev/net/http",
		"Package http provides HTTP client and server implementations.",
	} {
		if !strings.Contains(out, want) {
			t.Errorf("output missing %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "Third Result") {
		t.Errorf("output should have been capped at max_results=2:\n%s", out)
	}
}

func TestWebSearchNoResults(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(`<html><body><p>No results</p></body></html>`))
	}))
	defer srv.Close()

	tool := NewWebSearchTool(
		WithEndpoint(srv.URL),
		WithAllowLoopbackForTest(true),
	)
	args, _ := json.Marshal(map[string]any{"query": "nonexistent-xyz-123"})
	out, err := tool.Execute(context.Background(), args)
	if err != nil {
		t.Fatalf("Execute failed: %v", err)
	}
	if !strings.Contains(out, "No results found") {
		t.Errorf("expected no results message, got %q", out)
	}
}

func TestWebSearchRejectsEmptyQueryAndInvalidArgs(t *testing.T) {
	tool := NewWebSearchTool()
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{"query":"   "}`)); err == nil {
		t.Error("expected error for empty query")
	}
	if _, err := tool.Execute(context.Background(), json.RawMessage(`{invalid`)); err == nil {
		t.Error("expected error for invalid JSON")
	}
}

func TestWebSearchBlocksSSRFAndRedirect(t *testing.T) {
	blockedEndpoints := []string{
		"http://127.0.0.1:8080/search",
		"http://[::1]:8080/search",
		"http://169.254.169.254/latest/meta-data/",
		"http://10.0.0.1/search",
		"http://192.168.1.1/search",
		"file:///etc/passwd",
		"ftp://example.com/search",
	}
	for _, ep := range blockedEndpoints {
		tool := NewWebSearchTool(WithEndpoint(ep))
		args, _ := json.Marshal(map[string]any{"query": "test"})
		if _, err := tool.Execute(context.Background(), args); err == nil {
			t.Errorf("expected SSRF/scheme block for endpoint %q", ep)
		}
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, "http://169.254.169.254/latest/meta-data/", http.StatusFound)
	}))
	defer srv.Close()

	tool := NewWebSearchTool(
		WithEndpoint(srv.URL),
		WithAllowLoopbackForTest(true),
	)
	args, _ := json.Marshal(map[string]any{"query": "test"})
	_, err := tool.Execute(context.Background(), args)
	if err == nil {
		t.Fatal("expected redirect to metadata IP to be blocked")
	}
	if !strings.Contains(err.Error(), "blocked") {
		t.Errorf("expected blocked error, got %v", err)
	}
}

func TestWebSearchBoundsBodyAndHandlesHTTPError(t *testing.T) {
	errSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		http.Error(w, "rate limited", http.StatusTooManyRequests)
	}))
	defer errSrv.Close()

	tool := NewWebSearchTool(
		WithEndpoint(errSrv.URL),
		WithAllowLoopbackForTest(true),
	)
	args, _ := json.Marshal(map[string]any{"query": "test"})
	if _, err := tool.Execute(context.Background(), args); err == nil {
		t.Error("expected error for HTTP 429")
	}

	// Oversized HTML should be capped at 128 KiB without failing.
	var sb strings.Builder
	sb.WriteString(`<html><body><a class="result-link" href="https://example.com/first">First</a><td class="result-snippet">`)
	sb.WriteString(strings.Repeat("x", webSearchMaxBodyBytes+4096))
	sb.WriteString(`</td><a class="result-link" href="https://example.com/after-cap">After Cap</a></body></html>`)
	bigSrv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "text/html")
		_, _ = w.Write([]byte(sb.String()))
	}))
	defer bigSrv.Close()

	bigTool := NewWebSearchTool(
		WithEndpoint(bigSrv.URL),
		WithAllowLoopbackForTest(true),
	)
	out, err := bigTool.Execute(context.Background(), args)
	if err != nil {
		t.Fatalf("Execute on oversized body failed: %v", err)
	}
	if strings.Contains(out, "After Cap") {
		t.Error("expected response body to be capped at 128 KiB")
	}
}
