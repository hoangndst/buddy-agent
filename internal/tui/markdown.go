package tui

import (
	"container/list"
	"os"
	"strings"
	"sync"

	"charm.land/glamour/v2"
	"charm.land/glamour/v2/styles"
	"github.com/charmbracelet/x/ansi"
)

const maxMarkdownOutputCacheEntries = 128

type markdownRendererKey struct {
	width      int
	light      bool
	hyperlinks bool
	style      string
	theme      string
}

type markdownOutputKey struct {
	width      int
	light      bool
	hyperlinks bool
	noColor    bool
	style      string
	theme      string
	source     string
}

type markdownOutputEntry struct {
	key   markdownOutputKey
	value string
}

var (
	markdownCacheMu       sync.Mutex
	markdownRendererCache = make(map[markdownRendererKey]*glamour.TermRenderer)
	markdownOutputCache   = make(map[markdownOutputKey]*list.Element)
	markdownOutputLRU     = list.New()
)

func getMarkdownRenderer(width int, style string, light, hyperlinks bool) (*glamour.TermRenderer, error) {
	theme := ActiveTheme()
	key := markdownRendererKey{width: width, light: light, hyperlinks: hyperlinks, style: style, theme: theme}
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
	theme := ActiveTheme()
	outKey := markdownOutputKey{width: width, light: light, hyperlinks: hyperlinks, noColor: noColor, style: style, theme: theme, source: source}
	markdownCacheMu.Lock()
	if elem, ok := markdownOutputCache[outKey]; ok {
		markdownOutputLRU.MoveToFront(elem)
		cached := elem.Value.(*markdownOutputEntry).value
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
	if elem, ok := markdownOutputCache[outKey]; ok {
		elem.Value.(*markdownOutputEntry).value = result
		markdownOutputLRU.MoveToFront(elem)
	} else {
		for markdownOutputLRU.Len() >= maxMarkdownOutputCacheEntries {
			back := markdownOutputLRU.Back()
			if back == nil {
				break
			}
			markdownOutputLRU.Remove(back)
			delete(markdownOutputCache, back.Value.(*markdownOutputEntry).key)
		}
		elem := markdownOutputLRU.PushFront(&markdownOutputEntry{key: outKey, value: result})
		markdownOutputCache[outKey] = elem
	}
	markdownCacheMu.Unlock()
	return result, nil
}

// closeUnclosedCodeFence appends a closing triple-backtick fence when source
// ends inside an open fenced code block so streaming output renders without flicker.
func closeUnclosedCodeFence(source string) string {
	if !strings.Contains(source, "```") {
		return source
	}
	open := false
	for _, line := range strings.Split(source, "\n") {
		trimmed := strings.TrimLeft(line, " \t")
		if strings.HasPrefix(trimmed, "```") {
			open = !open
		}
	}
	if !open {
		return source
	}
	if strings.HasSuffix(source, "\n") {
		return source + "```"
	}
	return source + "\n```"
}

func markdownStyle(width int) glamour.TermRendererOption {
	style := os.Getenv("GLAMOUR_STYLE")
	if style != "" && style != "dark" && style != "light" {
		return glamour.WithStandardStyle(style)
	}
	cfg := styles.DarkStyleConfig
	light := style == "light" || style == "" && isLightTerminal()
	if light {
		cfg = styles.LightStyleConfig
	}
	t := currentTheme()
	pick := func(p colorPair) string {
		if light {
			return p.light
		}
		return p.dark
	}
	accent := pick(t.Accent)
	code := pick(t.Code)
	link := pick(t.Info)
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
