package tui

import (
	"fmt"
	"os"
	"strings"
)

// GraphicsProtocol identifies a terminal inline image protocol.
type GraphicsProtocol uint8

const (
	// GraphicsNone means the terminal does not support inline images.
	GraphicsNone GraphicsProtocol = iota
	// GraphicsKitty uses the Kitty graphics protocol APC sequence.
	GraphicsKitty
	// GraphicsITerm2 uses the iTerm2 OSC 1337 inline image protocol.
	GraphicsITerm2
)

// DetectGraphicsProtocol inspects terminal environment variables and returns
// the supported inline image protocol, or GraphicsNone when unsupported,
// NO_COLOR is set, or TERM is "dumb".
func DetectGraphicsProtocol() GraphicsProtocol {
	if os.Getenv("NO_COLOR") != "" || os.Getenv("TERM") == "dumb" {
		return GraphicsNone
	}
	if os.Getenv("KITTY_WINDOW_ID") != "" || os.Getenv("TERM") == "xterm-kitty" {
		return GraphicsKitty
	}
	switch os.Getenv("TERM_PROGRAM") {
	case "iTerm.app", "WezTerm":
		return GraphicsITerm2
	}
	return GraphicsNone
}

// FormatInlineImage returns a terminal escape sequence rendering base64Data as
// an inline image using the auto-detected Kitty or iTerm2 protocol.
// Under unsupported terminals, NO_COLOR, TERM=dumb, or empty data, it returns
// "" so callers fall back cleanly to text chips like [img: name.png].
func FormatInlineImage(mimeType, base64Data string, cols int) string {
	data := strings.TrimSpace(base64Data)
	if data == "" {
		return ""
	}
	// Strip whitespace/newlines from base64 payload, then reject any non-base64 byte
	// so untrusted input cannot break out of Kitty APC or iTerm2 OSC 1337 framing.
	data = strings.Map(func(r rune) rune {
		if r == '\n' || r == '\r' || r == ' ' || r == '\t' {
			return -1
		}
		return r
	}, data)
	if data == "" || !isStrictBase64(data) {
		return ""
	}
	if cols <= 0 {
		cols = 20
	}
	switch DetectGraphicsProtocol() {
	case GraphicsKitty:
		return formatKittyImage(data, cols)
	case GraphicsITerm2:
		return formatITerm2Image(mimeType, data, cols)
	default:
		return ""
	}
}

func formatKittyImage(base64Data string, cols int) string {
	const chunkSize = 4096
	if len(base64Data) <= chunkSize {
		return fmt.Sprintf("\x1b_Gf=100,a=T,c=%d;%s\x1b\\", cols, base64Data)
	}
	var b strings.Builder
	for offset := 0; offset < len(base64Data); offset += chunkSize {
		end := min(offset+chunkSize, len(base64Data))
		more := 0
		if end < len(base64Data) {
			more = 1
		}
		if offset == 0 {
			fmt.Fprintf(&b, "\x1b_Gf=100,a=T,c=%d,m=%d;%s\x1b\\", cols, more, base64Data[offset:end])
		} else {
			fmt.Fprintf(&b, "\x1b_Gm=%d;%s\x1b\\", more, base64Data[offset:end])
		}
	}
	return b.String()
}

func isStrictBase64(s string) bool {
	for i := 0; i < len(s); i++ {
		c := s[i]
		if (c >= 'A' && c <= 'Z') || (c >= 'a' && c <= 'z') || (c >= '0' && c <= '9') || c == '+' || c == '/' || c == '=' {
			continue
		}
		return false
	}
	return true
}

func formatITerm2Image(mimeType, base64Data string, cols int) string {
	params := fmt.Sprintf("inline=1;width=%d;preserveAspectRatio=1", cols)
	if mimeType = strings.TrimSpace(mimeType); mimeType != "" {
		// Sanitize mimeType to keep OSC 1337 framing intact.
		mimeType = strings.Map(func(r rune) rune {
			if r < 0x20 || r == 0x7f || r == ';' || r == ':' {
				return -1
			}
			return r
		}, mimeType)
		if mimeType != "" {
			params += ";type=" + mimeType
		}
	}
	return fmt.Sprintf("\x1b]1337;File=%s:%s\a", params, base64Data)
}
