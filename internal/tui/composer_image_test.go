package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestComposerImageChipsInlinePreview(t *testing.T) {
	// Under Kitty terminal, AddImageWithPreview emits APC sequence + chip label.
	t.Run("kitty emits inline preview", func(t *testing.T) {
		t.Setenv("NO_COLOR", "")
		t.Setenv("TERM", "xterm-kitty")
		t.Setenv("KITTY_WINDOW_ID", "1")
		t.Setenv("TERM_PROGRAM", "")

		c := NewComposer(nil)
		c.AddImageWithPreview("shot.png", "image/png", "YWJj")
		view := c.ImageChipsView()
		if !strings.Contains(view, "\x1b_Gf=100,a=T,c=20;YWJj\x1b\\") {
			t.Fatalf("expected Kitty inline sequence, got %q", view)
		}
		if !strings.Contains(ansi.Strip(view), "[img: shot.png]") {
			t.Fatalf("expected chip label in view, got %q", ansi.Strip(view))
		}

		c.RemoveImage(0)
		if c.ImageChipsView() != "" {
			t.Fatalf("expected empty chips after RemoveImage, got %q", c.ImageChipsView())
		}
	})

	// Under NO_COLOR or dumb terminal, falls back cleanly to plain [img: label] chip.
	t.Run("no_color falls back to chip", func(t *testing.T) {
		t.Setenv("NO_COLOR", "1")
		t.Setenv("TERM", "xterm-kitty")
		t.Setenv("KITTY_WINDOW_ID", "1")

		c := NewComposer(nil)
		c.AddImageWithPreview("shot.png", "image/png", "YWJj")
		view := c.ImageChipsView()
		if strings.Contains(view, "\x1b_G") {
			t.Fatalf("expected no inline escape sequence under NO_COLOR, got %q", view)
		}
		if !strings.Contains(ansi.Strip(view), "[img: shot.png]") {
			t.Fatalf("expected fallback chip label, got %q", ansi.Strip(view))
		}

		c.ClearImages()
		if c.ImageChipsView() != "" {
			t.Fatalf("expected empty chips after ClearImages, got %q", c.ImageChipsView())
		}
	})
}
