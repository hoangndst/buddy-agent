package tui

import (
	"os"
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

func diffChromaStyle() *chroma.Style {
	name := "monokai"
	if isLightTerminal() {
		name = "github"
	}
	if s := styles.Get(name); s != nil {
		return s
	}
	return styles.Fallback
}

// highlightDiffCode applies Chroma syntax highlighting to a single line of code
// from a diff file while preserving a diff tint for added/deleted lines.
// Falls back to plain styling when NO_COLOR is set, TERM=dumb, or no lexer matches.
func highlightDiffCode(filename, code, kind string) string {
	if diffColorDisabled() {
		return code
	}
	t := currentTheme()
	var fallback lipgloss.Style
	var bg lipgloss.Style
	hasBg := false
	switch kind {
	case "+":
		fallback = lipgloss.NewStyle().Foreground(pairColor(t.DiffAdd))
		bg = lipgloss.NewStyle().Background(ThemeColor("#E8F5E9", "#162B1E"))
		hasBg = true
	case "-":
		fallback = lipgloss.NewStyle().Foreground(pairColor(t.DiffDel))
		bg = lipgloss.NewStyle().Background(ThemeColor("#FDECEC", "#2E1719"))
		hasBg = true
	default:
		fallback = lipgloss.NewStyle()
	}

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
		prefix := lipgloss.NewStyle().Bold(true).Foreground(pairColor(t.DiffAdd)).Render("+")
		highlighted := prefix + highlightDiffCode(filename, clean[1:], "+")
		return ansi.Cut(highlighted, col, col+width)
	case strings.HasPrefix(clean, "-"):
		prefix := lipgloss.NewStyle().Bold(true).Foreground(pairColor(t.DiffDel)).Render("-")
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
	t := currentTheme()
	trimmed := padOrTruncate(line, colW)
	if kind == "" && len(trimmed) > 0 {
		return ansi.Cut(highlightDiffCode(filename, trimmed, " "), 0, colW)
	}
	if len(trimmed) == 0 {
		return strings.Repeat(" ", colW)
	}
	prefixChar := trimmed[:1]
	rest := trimmed[1:]
	var prefixStyle lipgloss.Style
	if kind == "+" {
		prefixStyle = lipgloss.NewStyle().Bold(true).Foreground(pairColor(t.DiffAdd))
	} else {
		prefixStyle = lipgloss.NewStyle().Bold(true).Foreground(pairColor(t.DiffDel))
	}
	styled := prefixStyle.Render(prefixChar) + highlightDiffCode(filename, rest, kind)
	if pad := colW - ansi.StringWidth(styled); pad > 0 {
		styled += strings.Repeat(" ", pad)
	}
	return styled
}
