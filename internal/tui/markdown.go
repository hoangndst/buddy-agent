package tui

import (
	"os"
	"strings"
	"sync"

	"charm.land/glamour/v2"
	"charm.land/glamour/v2/styles"
	"github.com/charmbracelet/x/ansi"
)

type markdownRendererKey struct {
	width      int
	light      bool
	hyperlinks bool
	style      string
}

type markdownOutputKey struct {
	width      int
	light      bool
	hyperlinks bool
	noColor    bool
	style      string
	source     string
}

var (
	markdownCacheMu       sync.Mutex
	markdownRendererCache = make(map[markdownRendererKey]*glamour.TermRenderer)
	markdownOutputCache   = make(map[markdownOutputKey]string)
)

func getMarkdownRenderer(width int, style string, light, hyperlinks bool) (*glamour.TermRenderer, error) {
	key := markdownRendererKey{width: width, light: light, hyperlinks: hyperlinks, style: style}
	markdownCacheMu.Lock()
	defer markdownCacheMu.Unlock()
	if r, ok := markdownRendererCache[key]; ok {
		return r, nil
	}
	r, err := glamour.NewTermRenderer(markdownStyle(width), glamour.WithWordWrap(width), glamour.WithInlineTableLinks(hyperlinks))
	if err != nil {
		return nil, err
	}
	if len(markdownRendererCache) >= 32 {
		clear(markdownRendererCache)
	}
	markdownRendererCache[key] = r
	return r, nil
}

// RenderMarkdown renders source Markdown for the available terminal width.
func RenderMarkdown(source string, width int) (string, error) {
	if width < 1 {
		width = 1
	}
	style := os.Getenv("GLAMOUR_STYLE")
	light := style == "light" || style == "" && isLightTerminal()
	hyperlinks := supportsHyperlinks()
	noColor := os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb"
	outKey := markdownOutputKey{width: width, light: light, hyperlinks: hyperlinks, noColor: noColor, style: style, source: source}
	markdownCacheMu.Lock()
	if cached, ok := markdownOutputCache[outKey]; ok {
		markdownCacheMu.Unlock()
		return cached, nil
	}
	markdownCacheMu.Unlock()

	preprocessed := source
	if strings.Contains(preprocessed, "mermaid") || strings.Contains(strings.ToLower(preprocessed), "mermaid") {
		preprocessed = renderMermaidFences(preprocessed, max(1, width-8))
	}
	preprocessed = stackNarrowTables(preprocessed, width)
	renderer, err := getMarkdownRenderer(width, style, light, hyperlinks)
	if err != nil {
		return "", err
	}
	rendered, err := renderer.Render(preprocessed)
	if err != nil {
		return "", err
	}
	if hyperlinks {
		rendered = compactMarkdownLinks(rendered)
	}
	if noColor {
		rendered = ansi.Strip(rendered)
		lines := strings.Split(rendered, "\n")
		for i := range lines {
			lines[i] = strings.TrimRight(lines[i], " ")
		}
		rendered = strings.Join(lines, "\n")
	}
	result := strings.TrimRight(fixMarkdownIndent(preprocessed, rendered, width), "\n")
	markdownCacheMu.Lock()
	if len(markdownOutputCache) >= 32 {
		clear(markdownOutputCache)
	}
	markdownOutputCache[outKey] = result
	markdownCacheMu.Unlock()
	return result, nil
}

func markdownStyle(width int) glamour.TermRendererOption {
	style := os.Getenv("GLAMOUR_STYLE")
	if style != "" && style != "dark" && style != "light" {
		return glamour.WithStandardStyle(style)
	}
	cfg := styles.DarkStyleConfig
	accent, code, link := "#EFA276", "#9BDCA5", "#85BAF9"
	if style == "light" || style == "" && isLightTerminal() {
		cfg = styles.LightStyleConfig
		accent, code, link = "#A94721", "#226639", "#15599A"
	}
	bold := true
	cfg.Heading.Color = &accent
	cfg.H1.BackgroundColor = nil
	cfg.H1.Color = &accent
	cfg.H6.Color = &accent
	cfg.H6.Bold = &bold
	cfg.Code.Color = &code
	cfg.Code.BackgroundColor = nil
	cfg.Code.Prefix, cfg.Code.Suffix = "", ""
	cfg.LinkText.Color = &link
	cfg.LinkText.Underline = &bold
	cfg.HorizontalRule.Format = "\n" + strings.Repeat("─", max(1, width-4)) + "\n"
	return glamour.WithStyles(cfg)
}

// Glamour emits a label and its destination as adjacent OSC 8 links.
// Drop the second only if it spells the full destination, even across wraps.
func compactMarkdownLinks(s string) string {
	if !strings.Contains(s, "\x1b]8;") {
		return s
	}
	matches := osc8SegmentPattern.FindAllStringSubmatchIndex(s, -1)
	var out strings.Builder
	pos := 0
	for i := 1; i < len(matches); i++ {
		prev := matches[i-1]
		target := s[prev[2]:prev[3]]
		if target == "" || strings.TrimSpace(ansi.Strip(s[prev[6]:prev[7]])) == "" {
			continue
		}
		remaining := target
		for j := i; j < len(matches); j++ {
			m := matches[j]
			if s[m[2]:m[3]] != target || strings.TrimSpace(ansi.Strip(s[matches[j-1][1]:m[0]])) != "" {
				break
			}
			part := ansi.Strip(s[m[6]:m[7]])
			if !strings.HasPrefix(remaining, part) {
				break
			}
			remaining = remaining[len(part):]
			if remaining == "" {
				out.WriteString(s[pos:prev[1]])
				pos = m[1]
				i = j + 1
				break
			}
		}
	}
	if pos == 0 {
		return s
	}
	out.WriteString(s[pos:])
	return out.String()
}
