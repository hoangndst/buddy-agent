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
	"net/netip"
	"net/url"
	"strings"
	"time"
)

const (
	webFetchTimeout      = 20 * time.Second
	webFetchMaxBodyBytes = 256 * 1024 // 256 KiB
	webFetchDefaultChars = 16000
	webFetchMaxChars     = 32000
	webFetchMaxRedirects = 10
)

var blockedPrefixes = []netip.Prefix{
	netip.MustParsePrefix("0.0.0.0/8"),     // RFC 1122 "this network" (routes locally on Linux)
	netip.MustParsePrefix("100.64.0.0/10"), // RFC 6598 CGNAT
	netip.MustParsePrefix("198.18.0.0/15"), // RFC 2544 benchmarking
	netip.MustParsePrefix("240.0.0.0/4"),   // RFC 1112 reserved (includes 255.255.255.255)
	netip.MustParsePrefix("64:ff9b::/96"),  // RFC 6052 NAT64
	netip.MustParsePrefix("100::/64"),      // RFC 6666 discard-only
}

// WebFetchTool fetches a public HTTP/HTTPS URL and returns readable text while
// blocking SSRF targets (loopback, private, link-local, metadata, multicast,
// unspecified, and ULA IPv6 addresses) on both initial requests and redirects.
type WebFetchTool struct {
	allowLoopback bool // only set in unit tests using httptest
}

// NewWebFetchTool creates an SSRF-safe web_fetch tool.
func NewWebFetchTool() *WebFetchTool {
	return &WebFetchTool{}
}

// Name returns the tool identifier.
func (w *WebFetchTool) Name() string {
	return "web_fetch"
}

// ReadOnly declares that web_fetch does not mutate local workspace state.
func (w *WebFetchTool) ReadOnly() bool {
	return true
}

// Description returns a human-readable explanation of the tool.
func (w *WebFetchTool) Description() string {
	return "Fetch a public http/https URL and extract readable text content (blocks private/loopback/metadata IPs, 20s timeout, 256 KiB limit)."
}

// Parameters returns the JSON schema for web_fetch arguments.
func (w *WebFetchTool) Parameters() any {
	return map[string]any{
		"type": "object",
		"properties": map[string]any{
			"url": map[string]any{
				"type":        "string",
				"description": "The public http:// or https:// URL to fetch.",
			},
			"max_chars": map[string]any{
				"type":        "integer",
				"description": fmt.Sprintf("Maximum characters to return (default %d, max %d).", webFetchDefaultChars, webFetchMaxChars),
			},
		},
		"required": []string{"url"},
	}
}

type webFetchInput struct {
	URL      string `json:"url"`
	MaxChars int    `json:"max_chars"`
}

// Execute fetches the requested URL safely and returns extracted readable text.
func (w *WebFetchTool) Execute(ctx context.Context, raw json.RawMessage) (string, error) {
	var input webFetchInput
	if err := json.Unmarshal(raw, &input); err != nil {
		return "", fmt.Errorf("invalid arguments: %w", err)
	}

	parsedURL, err := validateFetchURL(input.URL)
	if err != nil {
		return "", err
	}

	maxChars := input.MaxChars
	if maxChars <= 0 {
		maxChars = webFetchDefaultChars
	}
	if maxChars > webFetchMaxChars {
		maxChars = webFetchMaxChars
	}

	fetchCtx, cancel := context.WithTimeout(ctx, webFetchTimeout)
	defer cancel()

	client, transport := w.newHTTPClient()
	defer transport.CloseIdleConnections()
	req, err := http.NewRequestWithContext(fetchCtx, http.MethodGet, parsedURL.String(), nil)
	if err != nil {
		return "", fmt.Errorf("create request: %w", err)
	}
	req.Header.Set("User-Agent", "buddy-agent/web_fetch")
	req.Header.Set("Accept", "text/html, text/plain, application/json, application/xml;q=0.9, */*;q=0.1")

	resp, err := client.Do(req)
	if err != nil {
		return "", fmt.Errorf("fetch failed: %w", err)
	}
	defer func() { _ = resp.Body.Close() }()

	limited := io.LimitReader(resp.Body, webFetchMaxBodyBytes+1)
	body, err := io.ReadAll(limited)
	if err != nil {
		return "", fmt.Errorf("read response: %w", err)
	}
	bodyTruncated := len(body) > webFetchMaxBodyBytes
	if bodyTruncated {
		body = body[:webFetchMaxBodyBytes]
	}

	text := string(body)
	contentType := strings.ToLower(resp.Header.Get("Content-Type"))
	if strings.Contains(contentType, "html") || looksLikeHTML(text) {
		text = htmlToText(text)
	} else {
		text = strings.TrimSpace(text)
	}

	textTruncated := false
	runes := []rune(text)
	if len(runes) > maxChars {
		text = string(runes[:maxChars])
		textTruncated = true
	}

	var b strings.Builder
	fmt.Fprintf(&b, "URL: %s\nStatus: %s\n\n%s", resp.Request.URL.String(), resp.Status, text)
	if textTruncated || bodyTruncated {
		b.WriteString("\n\n[truncated]")
	}
	return b.String(), nil
}

func validateFetchURL(rawURL string) (*url.URL, error) {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return nil, errors.New("url cannot be empty")
	}
	u, err := url.Parse(rawURL)
	if err != nil {
		return nil, fmt.Errorf("invalid url: %w", err)
	}
	scheme := strings.ToLower(u.Scheme)
	if scheme != "http" && scheme != "https" {
		return nil, fmt.Errorf("unsupported url scheme %q (only http and https are allowed)", u.Scheme)
	}
	if u.Hostname() == "" {
		return nil, errors.New("url host cannot be empty")
	}
	return u, nil
}

func (w *WebFetchTool) newHTTPClient() (*http.Client, *http.Transport) {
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
			allowedIP, err := w.resolveAndValidateHost(ctx, host)
			if err != nil {
				return nil, err
			}
			// Dial the validated IP literal directly to prevent DNS rebinding.
			return dialer.DialContext(ctx, network, net.JoinHostPort(allowedIP.String(), port))
		},
		TLSHandshakeTimeout:   10 * time.Second,
		ResponseHeaderTimeout: 15 * time.Second,
	}
	client := &http.Client{
		Timeout:   webFetchTimeout,
		Transport: transport,
		CheckRedirect: func(req *http.Request, via []*http.Request) error {
			if len(via) >= webFetchMaxRedirects {
				return fmt.Errorf("stopped after %d redirects", webFetchMaxRedirects)
			}
			u, err := validateFetchURL(req.URL.String())
			if err != nil {
				return fmt.Errorf("blocked redirect: %w", err)
			}
			if _, err := w.resolveAndValidateHost(req.Context(), u.Hostname()); err != nil {
				return fmt.Errorf("blocked redirect: %w", err)
			}
			return nil
		},
	}
	return client, transport
}

func (w *WebFetchTool) resolveAndValidateHost(ctx context.Context, host string) (netip.Addr, error) {
	if addr, err := netip.ParseAddr(host); err == nil {
		if w.isBlockedAddr(addr) {
			return netip.Addr{}, fmt.Errorf("blocked SSRF target IP %s", addr.Unmap())
		}
		return addr, nil
	}

	addrs, err := net.DefaultResolver.LookupNetIP(ctx, "ip", host)
	if err != nil {
		return netip.Addr{}, fmt.Errorf("resolve host %q: %w", host, err)
	}
	if len(addrs) == 0 {
		return netip.Addr{}, fmt.Errorf("no IP addresses resolved for host %q", host)
	}
	for _, addr := range addrs {
		if w.isBlockedAddr(addr) {
			return netip.Addr{}, fmt.Errorf("blocked SSRF target %q resolved to disallowed IP %s", host, addr.Unmap())
		}
	}
	return addrs[0], nil
}

func (w *WebFetchTool) isBlockedAddr(addr netip.Addr) bool {
	if !addr.IsValid() {
		return true
	}
	addr = addr.Unmap()
	if w.allowLoopback && addr.IsLoopback() {
		return false
	}
	if addr.IsLoopback() ||
		addr.IsPrivate() ||
		addr.IsLinkLocalUnicast() ||
		addr.IsLinkLocalMulticast() ||
		addr.IsMulticast() ||
		addr.IsUnspecified() {
		return true
	}
	for _, prefix := range blockedPrefixes {
		if prefix.Contains(addr) {
			return true
		}
	}
	return false
}

func looksLikeHTML(s string) bool {
	trimmed := strings.ToLower(strings.TrimSpace(s))
	return strings.HasPrefix(trimmed, "<!doctype html") ||
		strings.HasPrefix(trimmed, "<html") ||
		strings.Contains(trimmed[:min(len(trimmed), 512)], "<body")
}

// htmlToText strips comments, <script>, <style>, <noscript>, and HTML tags,
// converting common block elements into newlines and unescaping entities.
func htmlToText(src string) string {
	var out strings.Builder
	out.Grow(len(src) / 2)

	i := 0
	n := len(src)
	for i < n {
		if src[i] != '<' {
			out.WriteByte(src[i])
			i++
			continue
		}
		// HTML comment <!-- ... -->
		if strings.HasPrefix(src[i:], "<!--") {
			end := strings.Index(src[i+4:], "-->")
			if end < 0 {
				break
			}
			i += 4 + end + 3
			continue
		}
		// Find end of tag, respecting quoted attributes.
		end := findTagEnd(src, i+1)
		if end < 0 {
			break
		}
		tagContent := strings.TrimSpace(src[i+1 : end])
		i = end + 1

		if tagContent == "" {
			continue
		}
		isClosing := strings.HasPrefix(tagContent, "/")
		name := extractTagName(tagContent)

		// Skip raw content of script/style/noscript/head elements.
		if !isClosing && (name == "script" || name == "style" || name == "noscript") {
			if !strings.HasSuffix(tagContent, "/") {
				closeIdx := findClosingTag(src, i, name)
				if closeIdx < 0 {
					break
				}
				i = closeIdx
			}
			continue
		}

		if isBlockTag(name) {
			out.WriteByte('\n')
		} else {
			out.WriteByte(' ')
		}
	}

	unescaped := html.UnescapeString(out.String())
	return normalizeWhitespace(unescaped)
}

func findTagEnd(src string, start int) int {
	var quote byte
	for i := start; i < len(src); i++ {
		c := src[i]
		if quote != 0 {
			if c == quote {
				quote = 0
			}
			continue
		}
		if c == '"' || c == '\'' {
			quote = c
			continue
		}
		if c == '>' {
			return i
		}
	}
	return -1
}

func extractTagName(tagContent string) string {
	s := strings.TrimLeft(tagContent, "/ \t\r\n")
	end := 0
	for end < len(s) {
		c := s[end]
		if c == ' ' || c == '\t' || c == '\r' || c == '\n' || c == '/' {
			break
		}
		end++
	}
	return strings.ToLower(s[:end])
}

func findClosingTag(src string, start int, tagName string) int {
	lower := strings.ToLower(src[start:])
	needle := "</" + tagName
	offset := 0
	for {
		idx := strings.Index(lower[offset:], needle)
		if idx < 0 {
			return -1
		}
		pos := start + offset + idx
		after := pos + len(needle)
		if after < len(src) {
			c := src[after]
			if c == '>' || c == ' ' || c == '\t' || c == '\r' || c == '\n' {
				end := strings.IndexByte(src[after:], '>')
				if end < 0 {
					return -1
				}
				return after + end + 1
			}
		}
		offset += idx + len(needle)
	}
}

func isBlockTag(name string) bool {
	switch name {
	case "br", "p", "div", "section", "article", "header", "footer", "main", "nav",
		"h1", "h2", "h3", "h4", "h5", "h6", "li", "ul", "ol", "tr", "td", "th",
		"pre", "blockquote", "hr", "title":
		return true
	}
	return false
}

func normalizeWhitespace(s string) string {
	lines := strings.Split(s, "\n")
	var cleaned []string
	blankRun := 0
	for _, line := range lines {
		fields := strings.Fields(line)
		if len(fields) == 0 {
			blankRun++
			if blankRun == 1 && len(cleaned) > 0 {
				cleaned = append(cleaned, "")
			}
			continue
		}
		blankRun = 0
		cleaned = append(cleaned, strings.Join(fields, " "))
	}
	return strings.TrimSpace(strings.Join(cleaned, "\n"))
}
