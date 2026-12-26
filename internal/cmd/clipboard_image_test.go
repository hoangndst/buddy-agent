package cmd

import (
	"bytes"
	"context"
	"encoding/base64"
	"errors"
	"image"
	"image/color"
	"image/png"
	"strings"
	"testing"
	"time"

	"github.com/hoangndst/buddy-agent/internal/agent/provider"
)

func makeTestPNG(t *testing.T) []byte {
	t.Helper()
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 255, G: 0, B: 0, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	return buf.Bytes()
}

func TestReadClipboardImageWayland(t *testing.T) {
	pngBytes := makeTestPNG(t)
	var called []string

	part, err := readClipboardImage(
		context.Background(),
		"linux",
		func(k string) string {
			if k == "WAYLAND_DISPLAY" {
				return "wayland-0"
			}
			return ""
		},
		func(ctx context.Context, name string, args ...string) ([]byte, error) {
			called = append(called, name+" "+strings.Join(args, " "))
			if _, ok := ctx.Deadline(); !ok {
				t.Error("expected context deadline to be set")
			}
			if name == "wl-paste" {
				return pngBytes, nil
			}
			return nil, errors.New("unexpected command")
		},
	)
	if err != nil {
		t.Fatalf("readClipboardImage: %v", err)
	}
	if len(called) != 1 || called[0] != "wl-paste --type image/png" {
		t.Errorf("called = %v, want [wl-paste --type image/png]", called)
	}
	if part.MIMEType != "image/png" {
		t.Errorf("MIMEType = %q, want image/png", part.MIMEType)
	}
	if part.Filename != "clipboard.png" {
		t.Errorf("Filename = %q, want clipboard.png", part.Filename)
	}
	if got, want := part.Base64Data, base64.StdEncoding.EncodeToString(pngBytes); got != want {
		t.Error("Base64Data mismatch")
	}
}

func TestReadClipboardImageX11Fallback(t *testing.T) {
	pngBytes := makeTestPNG(t)
	var called []string

	part, err := readClipboardImage(
		context.Background(),
		"linux",
		func(string) string { return "" },
		func(_ context.Context, name string, args ...string) ([]byte, error) {
			called = append(called, name+" "+strings.Join(args, " "))
			if name == "xclip" {
				return nil, errors.New("xclip not available")
			}
			if name == "wl-paste" {
				return pngBytes, nil
			}
			return nil, errors.New("unexpected")
		},
	)
	if err != nil {
		t.Fatalf("readClipboardImage: %v", err)
	}
	if len(called) != 2 {
		t.Fatalf("expected 2 commands tried, got %v", called)
	}
	if called[0] != "xclip -selection clipboard -t image/png -o" {
		t.Errorf("first command = %q", called[0])
	}
	if part.MIMEType != "image/png" {
		t.Errorf("MIMEType = %q, want image/png", part.MIMEType)
	}
}

func TestReadClipboardImageDarwin(t *testing.T) {
	pngBytes := makeTestPNG(t)
	var gotName string

	part, err := readClipboardImage(
		context.Background(),
		"darwin",
		nil,
		func(_ context.Context, name string, args ...string) ([]byte, error) {
			gotName = name
			if len(args) < 2 || args[0] != "-e" {
				t.Errorf("unexpected osascript args: %v", args)
			}
			return pngBytes, nil
		},
	)
	if err != nil {
		t.Fatalf("readClipboardImage darwin: %v", err)
	}
	if gotName != "osascript" {
		t.Errorf("cmd = %q, want osascript", gotName)
	}
	if part.MIMEType != "image/png" {
		t.Errorf("MIMEType = %q, want image/png", part.MIMEType)
	}
}

func TestReadClipboardImageValidation(t *testing.T) {
	t.Run("unsupported os", func(t *testing.T) {
		_, err := readClipboardImage(context.Background(), "windows", nil, nil)
		if err == nil {
			t.Fatal("expected error for unsupported OS")
		}
	})

	t.Run("non-image mime rejected", func(t *testing.T) {
		_, err := readClipboardImage(
			context.Background(),
			"linux",
			func(string) string { return "" },
			func(_ context.Context, _ string, _ ...string) ([]byte, error) {
				return []byte("plain text not an image"), nil
			},
		)
		if err == nil || !strings.Contains(err.Error(), "unsupported clipboard image MIME") {
			t.Fatalf("expected MIME error, got %v", err)
		}
	})

	t.Run("oversized image rejected", func(t *testing.T) {
		huge := make([]byte, provider.MaxImageBytes+1)
		copy(huge, makeTestPNG(t))
		_, err := readClipboardImage(
			context.Background(),
			"linux",
			func(string) string { return "" },
			func(_ context.Context, _ string, _ ...string) ([]byte, error) {
				return huge, nil
			},
		)
		if err == nil || !strings.Contains(err.Error(), "exceeds maximum size") {
			t.Fatalf("expected size cap error, got %v", err)
		}
	})

	t.Run("empty clipboard rejected", func(t *testing.T) {
		_, err := readClipboardImage(
			context.Background(),
			"linux",
			func(string) string { return "" },
			func(_ context.Context, _ string, _ ...string) ([]byte, error) {
				return nil, nil
			},
		)
		if err == nil || !strings.Contains(err.Error(), "empty data") {
			t.Fatalf("expected empty error, got %v", err)
		}
	})

	t.Run("timeout stops retries", func(t *testing.T) {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Millisecond)
		defer cancel()
		calls := 0
		_, err := readClipboardImage(
			ctx,
			"linux",
			func(string) string { return "" },
			func(c context.Context, _ string, _ ...string) ([]byte, error) {
				calls++
				<-c.Done()
				return nil, c.Err()
			},
		)
		if err == nil {
			t.Fatal("expected timeout error")
		}
		if calls != 1 {
			t.Errorf("expected timeout to stop retries after 1 call, got %d", calls)
		}
	})
}

func TestReadClipboardImageUsesInjectedRunner(t *testing.T) {
	origGOOS := clipboardGOOS
	origGetenv := clipboardGetenv
	origRunner := clipboardCmdRunner
	t.Cleanup(func() {
		clipboardGOOS = origGOOS
		clipboardGetenv = origGetenv
		clipboardCmdRunner = origRunner
	})

	pngBytes := makeTestPNG(t)
	clipboardGOOS = "linux"
	clipboardGetenv = func(string) string { return "wayland-1" }
	clipboardCmdRunner = func(_ context.Context, name string, _ ...string) ([]byte, error) {
		if name != "wl-paste" {
			return nil, errors.New("expected wl-paste")
		}
		return pngBytes, nil
	}

	part, err := ReadClipboardImage(context.Background())
	if err != nil {
		t.Fatalf("ReadClipboardImage: %v", err)
	}
	if part.MIMEType != "image/png" {
		t.Errorf("MIMEType = %q, want image/png", part.MIMEType)
	}
}
