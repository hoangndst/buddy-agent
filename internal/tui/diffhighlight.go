package tui

import (
	"image/color"
	"os"
	"strconv"
	"strings"
	"sync"

	"charm.land/lipgloss/v2"
	"github.com/alecthomas/chroma/v2"
	"github.com/alecthomas/chroma/v2/lexers"
	"github.com/alecthomas/chroma/v2/styles"
	"github.com/charmbracelet/x/ansi"
)

var (
	diffLexerCacheMu sync.RWMutex
	diffLexerCache   = make(map[string]chroma.Lexer)
)

func diffColorDisabled() bool {
	return os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb"
}

func matchDiffLexer(filename string) chroma.Lexer {
	if filename == "" {
		return nil
	}
	diffLexerCacheMu.RLock()
	if lex, ok := diffLexerCache[filename]; ok {
		diffLexerCacheMu.RUnlock()
		return lex
	}
	diffLexerCacheMu.RUnlock()

	lex := lexers.Match(filename)
	if lex != nil {
		lex = chroma.Coalesce(lex)
	}
	diffLexerCacheMu.Lock()
	diffLexerCache[filename] = lex
	diffLexerCacheMu.Unlock()
	return lex
}

func hexIsLight(hex string) bool {
	hex = strings.TrimPrefix(strings.TrimSpace(hex), "#")
	if len(hex) != 6 {
		return false
	}
	r, err1 := strconv.ParseUint(hex[0:2], 16, 8)
	g, err2 := strconv.ParseUint(hex[2:4], 16, 8)
	b, err3 := strconv.ParseUint(hex[4:6], 16, 8)
	if err1 != nil || err2 != nil || err3 != nil {
		return false
	}
	// Relative luminance approximation (BT.601).
	lum := 0.299*float64(r) + 0.587*float64(g) + 0.114*float64(b)
	return lum > 140
}

func activeThemeIsLight() bool {
	t := currentTheme()
	bgHex := t.ChatBg.dark
	if isLightTerminal() {
		bgHex = t.ChatBg.light
	}
	return hexIsLight(bgHex)
}

func diffChromaStyle() *chroma.Style {
	t := currentTheme()
	light := activeThemeIsLight()
	var candidates []string
	switch t.Name {
	case "catppuccin":
		if light {
			candidates = []string{"catppuccin-latte", "github"}
		} else {
			candidates = []string{"catppuccin-mocha", "monokai"}
		}
	case "gruvbox":
		if light {
			candidates = []string{"gruvbox-light", "github"}
		} else {
			candidates = []string{"gruvbox", "monokai"}
		}
	case "tokyo-night":
		if light {
			candidates = []string{"github", "friendly"}
		} else {
			candidates = []string{"tokyonight-night", "dracula", "monokai"}
		}
	case "mono":
		if light {
			candidates = []string{"bw", "github"}
		} else {
			candidates = []string{"bw", "monokai"}
		}
	default:
		if light {
			candidates = []string{"github", "friendly"}
		} else {
			candidates = []string{"monokai", "dracula"}
		}
	}
	for _, name := range candidates {
		if s := styles.Get(name); s != nil && s != styles.Fallback {
			return s
		}
	}
	return styles.Fallback
}

func diffTintBgColor(kind string) (color.Color, bool) {
	light := activeThemeIsLight()
	switch kind {
	case "+":
		if light {
			return lipgloss.Color("#E8F5E9"), true
		}
		return lipgloss.Color("#162B1E"), true
	case "-":
		if light {
			return lipgloss.Color("#FDECEC"), true
		}
		return lipgloss.Color("#2E1719"), true
	default:
		return nil, false
	}
}

func diffTintStyle(kind string) (lipgloss.Style, bool) {
	bg, ok := diffTintBgColor(kind)
	if !ok {
		return lipgloss.NewStyle(), false
	}
	return lipgloss.NewStyle().Background(bg), true
}

func diffPrefixStyle(kind string) lipgloss.Style {
	t := currentTheme()
	st := lipgloss.NewStyle().Bold(true)
	if bg, ok := diffTintStyle(kind); ok {
		st = bg.Bold(true)
	}
	switch kind {
	case "+":
		return st.Foreground(pairColor(t.DiffAdd))
	case "-":
		return st.Foreground(pairColor(t.DiffDel))
	default:
		return st
	}
}

func diffFallbackStyle(kind string) lipgloss.Style {
	t := currentTheme()
	st := lipgloss.NewStyle()
	if bg, ok := diffTintStyle(kind); ok {
		st = bg
	}
	switch kind {
	case "+":
		return st.Foreground(pairColor(t.DiffAdd))
	case "-":
		return st.Foreground(pairColor(t.DiffDel))
	default:
		return st
	}
}

// highlightDiffCode applies Chroma syntax highlighting to a single line of code
// from a diff file while preserving a diff tint for added/deleted lines.
// Falls back to plain styling when NO_COLOR is set, TERM=dumb, or no lexer matches.
func highlightDiffCode(filename, code, kind string) string {
	if diffColorDisabled() {
		return code
	}
	t := currentTheme()
	fallback := diffFallbackStyle(kind)
	bg, hasBg := diffTintStyle(kind)

	lex := matchDiffLexer(filename)
	if lex == nil || code == "" {
		if kind == "+" || kind == "-" {
			return fallback.Render(code)
		}
		return code
	}

	iter, err := lex.Tokenise(nil, code)
	if err != nil {
		if kind == "+" || kind == "-" {
			return fallback.Render(code)
		}
		return code
	}

	cstyle := diffChromaStyle()
	var b strings.Builder
	for tok := iter(); tok != chroma.EOF; tok = iter() {
		val := strings.TrimSuffix(tok.Value, "\n")
		if val == "" {
			continue
		}
		entry := cstyle.Get(tok.Type)
		st := lipgloss.NewStyle()
		if hasBg {
			st = bg
		}
		if entry.Colour.IsSet() {
			st = st.Foreground(lipgloss.Color(entry.Colour.String()))
		} else if kind == "+" {
			st = st.Foreground(pairColor(t.DiffAdd))
		} else if kind == "-" {
			st = st.Foreground(pairColor(t.DiffDel))
		}
		if entry.Bold == chroma.Yes {
			st = st.Bold(true)
		}
		if entry.Italic == chroma.Yes {
			st = st.Italic(true)
		}
		b.WriteString(st.Render(val))
	}
	if b.Len() == 0 {
		if kind == "+" || kind == "-" {
			return fallback.Render(code)
		}
		return code
	}
	return b.String()
}

// styleDiffLineForFile styles a unified diff line with Chroma syntax highlighting
// for the given filename while preserving +/- diff tint and horizontal panning.
func styleDiffLineForFile(filename, fullLine string, col, width int) string {
	clean := inspectionText(fullLine)
	if diffColorDisabled() {
		return ansi.Cut(clean, col, col+width)
	}
	t := currentTheme()
	switch {
	case strings.HasPrefix(clean, "diff --git "),
		strings.HasPrefix(clean, "index "),
		strings.HasPrefix(clean, "--- "),
		strings.HasPrefix(clean, "+++ "),
		strings.HasPrefix(clean, "new file mode "),
		strings.HasPrefix(clean, "deleted file mode "),
		strings.HasPrefix(clean, "rename "):
		return lipgloss.NewStyle().Bold(true).Render(ansi.Cut(clean, col, col+width))
	case strings.HasPrefix(clean, "@@"):
		return lipgloss.NewStyle().Foreground(pairColor(t.DiffHunk)).Render(ansi.Cut(clean, col, col+width))
	case strings.HasPrefix(clean, "+"):
		prefix := diffPrefixStyle("+").Render("+")
		highlighted := prefix + highlightDiffCode(filename, clean[1:], "+")
		return ansi.Cut(highlighted, col, col+width)
	case strings.HasPrefix(clean, "-"):
		prefix := diffPrefixStyle("-").Render("-")
		highlighted := prefix + highlightDiffCode(filename, clean[1:], "-")
		return ansi.Cut(highlighted, col, col+width)
	case strings.HasPrefix(clean, " "):
		highlighted := " " + highlightDiffCode(filename, clean[1:], " ")
		return ansi.Cut(highlighted, col, col+width)
	default:
		return ansi.Cut(clean, col, col+width)
	}
}

func renderSideBySideCell(filename, line string, colW int, kind string) string {
	if diffColorDisabled() {
		return padOrTruncate(line, colW)
	}
	trimmed := padOrTruncate(line, colW)
	if kind == "" && len(trimmed) > 0 {
		return ansi.Cut(highlightDiffCode(filename, trimmed, " "), 0, colW)
	}
	if len(trimmed) == 0 {
		return strings.Repeat(" ", colW)
	}
	prefixChar := trimmed[:1]
	rest := trimmed[1:]
	styled := diffPrefixStyle(kind).Render(prefixChar) + highlightDiffCode(filename, rest, kind)
	if pad := colW - ansi.StringWidth(styled); pad > 0 {
		padStr := strings.Repeat(" ", pad)
		if bg, ok := diffTintStyle(kind); ok {
			padStr = bg.Render(padStr)
		}
		styled += padStr
	}
	return styled
}
