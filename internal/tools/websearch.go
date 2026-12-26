package tools

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"html"
	"io"
	"net"
	"net/http"
	"net/url"
	"regexp"
	"strings"
	"time"
)

const (
	defaultWebSearchEndpoint = "https://lite.duckduckgo.com/lite/"
	webSearchTimeout         = 15 * time.Second
	webSearchMaxBodyBytes    = 128 * 1024 // 128 KiB
	webSearchDefaultResults  = 5
	webSearchMaxResults      = 10
	webSearchMaxRedirects    = 10
)

// WebSearchResult represents a single parsed search result.
type WebSearchResult struct {
	Title   string `json:"title"`
	URL     string `json:"url"`
	Snippet string `json:"snippet"`
}

// WebSearchOption configures a WebSearchTool.
type WebSearchOption func(*WebSearchTool)

// WithEndpoint overrides the search endpoint URL (for example in unit tests or self-hosted deployments).
func WithEndpoint(endpoint string) WebSearchOption {
	return func(s *WebSearchTool) {
		s.endpoint = strings.TrimSpace(endpoint)
	}
}

// WithAllowLoopbackForTest permits loopback destinations during httptest unit tests.
func WithAllowLoopbackForTest(allow bool) WebSearchOption {
	return func(s *WebSearchTool) {
		s.allowLoopback = allow
	}
}

// WebSearchTool queries a web search endpoint (DuckDuckGo Lite HTML by default)
// with the same SSRF protections as WebFetchTool (no proxy, disabled keep-alives,
// IP validation on initial dial and every redirect, 15s timeout, 128 KiB cap).
type WebSearchTool struct {
	endpoint      string
	allowLoopback bool
}

// NewWebSearchTool creates an SSRF-safe web_search tool.
func NewWebSearchTool(opts ...WebSearchOption) *WebSearchTool {
	s := &WebSearchTool{
		endpoint: defaultWebSearchEndpoint,
	}
	for _, opt := range opts {
		if opt != nil {
			opt(s)
		}
	}
	return s
}

// Name returns the tool identifier.
func (s *WebSearchTool) Name() string {
	return "web_search"
}

// ReadOnly declares that web_search does not mutate local workspace state.
func (s *WebSearchTool) ReadOnly() bool {
	return true
}

// Description returns a human-readable explanation of the tool.
func (s *WebSearchTool) Description() string {
	return "Search the web using DuckDuckGo Lite (no API key required) and return structured title/URL/snippet results (SSRF-safe, 15s timeout, 128 KiB limit)."
}

// Parameters returns the JSON schema for web_search arguments.
func (s *WebSearchTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"query": map[string]any{
				"type":        "string",
				"description": "The search query string.",
			},
			"max_results": map[string]any{
				"type":        "integer",
				"description": fmt.Sprintf("Maximum number of results to return (default %d, max %d).", webSearchDefaultResults, webSearchMaxResults),
			},
		},
		"required": []string{"query"},
	}
}

type webSearchInput struct {
	Query      string `json:"query"`
	MaxResults int    `json:"max_results"`
}

// Execute performs the web search safely and returns formatted results.
func (s *WebSearchTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	var input webSearchInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}

	query := strings.TrimSpace(input.Query)
	if query == "" {
		return "", errors.New("query cannot be empty")
	}

	maxResults := input.MaxResults
	if maxResults <= 0 {
		maxResults = webSearchDefaultResults
	}
	if maxResults > webSearchMaxResults {
		maxResults = webSearchMaxResults
	}

	endpoint := strings.TrimSpace(s.endpoint)
	if endpoint == "" {
		endpoint = defaultWebSearchEndpoint
	}
	parsedEndpoint, err := validateFetchURL(endpoint)
	if err != nil {
		return "", fmt.Errorf("invalid search endpoint: %w", err)
	}
	q := parsedEndpoint.Query()
	q.Set("q", query)
	parsedEndpoint.RawQuery = q.Encode()

	searchCtx, cancel := context.WithTimeout(ctx, webSearchTimeout)
	defer cancel()

	client, transport := s.newHTTPClient()
	defer transport.CloseIdleConnections()

	req, err := http.NewRequestWithContext(searchCtx, http.MethodGet, parsedEndpoint.String(), nil)
	if err != nil {
		return "", fmt.Errorf("create search request: %w", err)
	}
	req.Header.Set("User-Agent", "buddy-agent/web_search")
	req.Header.Set("Accept", "text/html, application/xhtml+xml;q=0.9, */*;q=0.1")

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("search failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	if resp.StatusCode < 200 || resp.StatusCode >= 300 {
		return "", fmt.Errorf("search returned HTTP %s", resp.Status)
	}

	limited := io.LimitReader(resp.Body, webSearchMaxBodyBytes+1)
	body, err := io.ReadAll(limited)
	if err != nil {
		return "", fmt.Errorf("read search response: %w", err)
	}
	if len(body) > webSearchMaxBodyBytes {
		body = body[:webSearchMaxBodyBytes]
	}

	results := parseDuckDuckGoLite(string(body), maxResults)
	return formatSearchResults(query, results), nil
}

func (s *WebSearchTool) newHTTPClient() (*http.Client, *http.Transport) {
	guard := &WebFetchTool{allowLoopback: s.allowLoopback}
	dialer := &net.Dialer{
		Timeout:   10 * time.Second,
		KeepAlive: 30 * time.Second,
	}
	transport := &http.Transport{
		Proxy:             nil, // Never route through an external proxy that bypasses IP checks.
		DisableKeepAlives: true,
		DialContext: func(ctx context.Context, network, addr string) (net.Conn, error) {
			host, port, err := net.SplitHostPort(addr)
			if err != nil {
				return nil, fmt.Errorf("invalid target address %q: %w", addr, err)
			}
			allowedIP, err := guard.resolveAndValidateHost(ctx, host)
			if err != nil {
				return nil, err
			}
			// Dial the validated IP literal directly to prevent DNS rebinding.
			return dialer.DialContext(ctx, network, net.JoinHostPort(allowedIP.String(), port))
		},
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: webSearchTimeout,
	}
	client := &http.Client{
		Timeout:   webSearchTimeout,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= webSearchMaxRedirects {
				return fmt.Errorf("stopped after %d redirects", webSearchMaxRedirects)
			}
			u, err := validateFetchURL(req.URL.String())
			if err != nil {
				return fmt.Errorf("blocked redirect: %w", err)
			}
			if _, err := guard.resolveAndValidateHost(req.Context(), u.Hostname()); err != nil {
				return fmt.Errorf("blocked redirect: %w", err)
			}
			return nil
		},
	}
	return client, transport
}

var (
	ddgAnchorRe     = regexp.MustCompile(`(?is)<a\b([^>]*)>(.*?)</a>`)
	ddgHrefAttrRe   = regexp.MustCompile(`(?is)\bhref\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>` + "`" + `]+))`)
	ddgClassAttrRe  = regexp.MustCompile(`(?is)\bclass\s*=\s*(?:"([^"]*)"|'([^']*)'|([^\s"'=<>` + "`" + `]+))`)
	ddgSnippetCellRe = regexp.MustCompile(`(?is)<td\b([^>]*)>(.*?)</td>`)
)

func parseDuckDuckGoLite(doc string, maxResults int) []WebSearchResult {
	if maxResults <= 0 {
		return nil
	}

	type rawAnchor struct {
		pos   int
		title string
		url   string
	}
	type rawSnippet struct {
		pos  int
		text string
	}

	var anchors []rawAnchor
	for _, m := range ddgAnchorRe.FindAllStringSubmatchIndex(doc, -1) {
		attrs := doc[m[2]:m[3]]
		classVal := extractAttr(ddgClassAttrRe, attrs)
		if !hasCSSClass(classVal, "result-link") {
			continue
		}
		href := html.UnescapeString(strings.TrimSpace(extractAttr(ddgHrefAttrRe, attrs)))
		resolved := resolveDDGURL(href)
		if resolved == "" {
			continue
		}
		title := cleanHTMLFragment(doc[m[4]:m[5]])
		if title == "" {
			title = resolved
		}
		anchors = append(anchors, rawAnchor{
			pos:   m[0],
			title: title,
			url:   resolved,
		})
	}

	var snippets []rawSnippet
	for _, m := range ddgSnippetCellRe.FindAllStringSubmatchIndex(doc, -1) {
		attrs := doc[m[2]:m[3]]
		classVal := extractAttr(ddgClassAttrRe, attrs)
		if !hasCSSClass(classVal, "result-snippet") {
			continue
		}
		text := cleanHTMLFragment(doc[m[4]:m[5]])
		snippets = append(snippets, rawSnippet{
			pos:  m[0],
			text: text,
		})
	}

	results := make([]WebSearchResult, 0, min(len(anchors), maxResults))
	snipIdx := 0
	for i, a := range anchors {
		if len(results) >= maxResults {
			break
		}
		nextAnchorPos := len(doc)
		if i+1 < len(anchors) {
			nextAnchorPos = anchors[i+1].pos
		}
		snippet := ""
		for snipIdx < len(snippets) && snippets[snipIdx].pos < a.pos {
			snipIdx++
		}
		if snipIdx < len(snippets) && snippets[snipIdx].pos < nextAnchorPos {
			snippet = snippets[snipIdx].text
			snipIdx++
		}
		results = append(results, WebSearchResult{
			Title:   a.title,
			URL:     a.url,
			Snippet: snippet,
		})
	}
	return results
}

func extractAttr(re *regexp.Regexp, attrs string) string {
	m := re.FindStringSubmatch(attrs)
	if m == nil {
		return ""
	}
	for i := 1; i < len(m); i++ {
		if m[i] != "" {
			return m[i]
		}
	}
	return ""
}

func hasCSSClass(classAttr, target string) bool {
	for _, c := range strings.Fields(classAttr) {
		if strings.EqualFold(c, target) {
			return true
		}
	}
	return false
}

func resolveDDGURL(raw string) string {
	if raw == "" {
		return ""
	}
	if strings.HasPrefix(raw, "//") {
		raw = "https:" + raw
	}
	u, err := url.Parse(raw)
	if err != nil {
		return ""
	}
	// Unwrap DuckDuckGo redirect URLs (e.g. //duckduckgo.com/l/?uddg=https%3A%2F%2F...).
	if (u.Host == "" || strings.HasSuffix(strings.ToLower(u.Hostname()), "duckduckgo.com")) && strings.HasPrefix(u.Path, "/l/") {
		if target := u.Query().Get("uddg"); target != "" {
			if tu, err := url.Parse(target); err == nil && (tu.Scheme == "http" || tu.Scheme == "https") && tu.Hostname() != "" {
				return tu.String()
			}
		}
		return ""
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return ""
	}
	if u.Hostname() == "" {
		return ""
	}
	return u.String()
}

func cleanHTMLFragment(fragment string) string {
	return normalizeWhitespace(htmlToText(fragment))
}

func formatSearchResults(query string, results []WebSearchResult) string {
	if len(results) == 0 {
		return fmt.Sprintf("No results found for %q.", query)
	}
	var b strings.Builder
	fmt.Fprintf(&b, "Search results for %q (%d):\n", query, len(results))
	for i, r := range results {
		fmt.Fprintf(&b, "\n%d. %s\n   URL: %s\n", i+1, r.Title, r.URL)
		if r.Snippet != "" {
			fmt.Fprintf(&b, "   %s\n", r.Snippet)
		}
	}
	return strings.TrimRight(b.String(), "\n")
}
