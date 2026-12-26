package cmd

import (
	"bytes"
	"encoding/base64"
	"image"
	"image/color"
	"image/png"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hoangndst/buddy-agent/internal/cmdutil"
	"github.com/hoangndst/buddy-agent/internal/daemon/protocol"
	"github.com/hoangndst/buddy-agent/internal/tui"
)

func writeTinyPNG(t *testing.T, dir, name string) string {
	t.Helper()
	p := filepath.Join(dir, name)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatalf("mkdir: %v", err)
	}
	img := image.NewRGBA(image.Rect(0, 0, 2, 2))
	img.Set(0, 0, color.RGBA{R: 255, A: 255})
	var buf bytes.Buffer
	if err := png.Encode(&buf, img); err != nil {
		t.Fatalf("encode png: %v", err)
	}
	if err := os.WriteFile(p, buf.Bytes(), 0o600); err != nil {
		t.Fatalf("write png: %v", err)
	}
	return p
}

func TestRootRegistersStatsAndImageFlag(t *testing.T) {
	f := &cmdutil.Factory{}
	root := NewRootCmd(f)

	foundStats := false
	for _, sub := range root.Commands() {
		if sub.Name() == "stats" {
			foundStats = true
			break
		}
	}
	if !foundStats {
		t.Fatal("expected root command to register `stats` subcommand")
	}

	flag := root.Flags().Lookup("image")
	if flag == nil {
		t.Fatal("expected root command to register --image / -i flag")
	}
	if flag.Shorthand != "i" {
		t.Errorf("expected shorthand -i, got %q", flag.Shorthand)
	}
}

func TestExtractImageAttachments(t *testing.T) {
	ws := t.TempDir()
	writeTinyPNG(t, ws, "shot.png")
	writeTinyPNG(t, ws, "docs/diagram.png")

	attachments, names := extractImageAttachments(ws, "Please inspect @shot.png and @docs/diagram.png, ignoring @missing.png and @notes.txt")
	if len(attachments) != 2 {
		t.Fatalf("expected 2 attachments, got %d (%v)", len(attachments), names)
	}
	if attachments[0].MIMEType != "image/png" || attachments[0].Filename != "shot.png" {
		t.Errorf("unexpected first attachment: %+v", attachments[0])
	}
	if _, err := base64.StdEncoding.DecodeString(attachments[0].Base64Data); err != nil {
		t.Errorf("invalid base64 data: %v", err)
	}
	if names[0] != "shot.png" || names[1] != "docs/diagram.png" {
		t.Errorf("unexpected names: %v", names)
	}
}

func TestLoadImageAttachments(t *testing.T) {
	ws := t.TempDir()
	writeTinyPNG(t, ws, "ui.png")

	f := &cmdutil.Factory{
		WorkDir: func() (string, error) { return ws, nil },
	}
	parts, err := loadImageAttachments(f, []string{"ui.png"})
	if err != nil {
		t.Fatalf("loadImageAttachments: %v", err)
	}
	if len(parts) != 1 || parts[0].MIMEType != "image/png" {
		t.Fatalf("unexpected parts: %+v", parts)
	}
	if _, err := loadImageAttachments(f, []string{"../escape.png"}); err == nil {
		t.Fatal("expected traversal path to be rejected")
	}
}

func TestExportTranscriptMarkdown(t *testing.T) {
	ws := t.TempDir()
	blocks := []TranscriptBlock{
		{Kind: BlockUserMessage, Role: "user", Body: "Explain this bug"},
		{Kind: BlockAssistantMessage, Role: "reasoning", Body: "Checking stack trace"},
		{Kind: BlockAssistantMessage, Role: "assistant", Body: "Here is the fix."},
		{Kind: BlockToolActivity, Header: "read_file: main.go", Body: "package main"},
	}

	rel, err := exportTranscriptMarkdown(ws, "out/transcript.md", blocks)
	if err != nil {
		t.Fatalf("exportTranscriptMarkdown: %v", err)
	}
	if rel != filepath.Join("out", "transcript.md") {
		t.Errorf("unexpected rel path: %q", rel)
	}

	data, err := os.ReadFile(filepath.Join(ws, rel))
	if err != nil {
		t.Fatalf("read exported file: %v", err)
	}
	content := string(data)
	for _, want := range []string{"# Buddy Conversation Transcript", "## You", "Explain this bug", "## Thinking", "Checking stack trace", "## Buddy", "Here is the fix.", "## Tool — read_file: main.go"} {
		if !strings.Contains(content, want) {
			t.Errorf("exported markdown missing %q\ncontent:\n%s", want, content)
		}
	}

	if _, err := exportTranscriptMarkdown(ws, "../escape.md", blocks); err == nil {
		t.Fatal("expected traversal export path to fail")
	}
	if _, err := exportTranscriptMarkdown(ws, "/tmp/abs.md", blocks); err == nil {
		t.Fatal("expected absolute export path to fail")
	}
}

func TestFormatUsageSummary(t *testing.T) {
	out := formatUsageSummary(&protocol.ConversationContextResult{
		Model:            "gpt-4o",
		ReasoningEffort:  "high",
		InputTokens:      1000,
		OutputTokens:     500,
		CacheReadTokens:  3000,
		ReasoningTokens:  200,
		EstimatedCostUSD: 0.01125,
		CacheHitRate:     0.75,
	})
	for _, want := range []string{"gpt-4o", "high", "1000 tokens", "500 tokens", "3000 tokens", "75.0%", "200 tokens", "$0.0112"} {
		if !strings.Contains(out, want) {
			t.Errorf("expected summary to contain %q\nsummary:\n%s", want, out)
		}
	}
}

func TestConversationTUI_EffortAndUsageCommands(t *testing.T) {
	ui := tui.NewModel(tui.Header{})
	ui.Width, ui.Height = 100, 30
	m := &conversationTUI{
		workspace: t.TempDir(),
		ui:        ui,
	}
	for _, c := range []tui.SlashCommand{
		{Name: "/effort"},
		{Name: "/usage"},
		{Name: "/cost"},
		{Name: "/export"},
	} {
		m.ui.Composer.Commands.Register(c)
	}

	// /effort high without active conversation updates local state.
	_ = m.handlePromptInput("/effort high")
	if m.reasoningEffort != "high" {
		t.Fatalf("expected reasoningEffort=high, got %q", m.reasoningEffort)
	}
	// Invalid /effort sets errorText.
	_ = m.handlePromptInput("/effort ultra")
	if !strings.Contains(m.errorText, "Invalid effort") {
		t.Fatalf("expected invalid effort error, got %q", m.errorText)
	}
	m.errorText = ""

	// /usage renders summary block.
	m.estimatedCostUSD = 0.025
	_ = m.handlePromptInput("/usage")
	if len(m.ui.Transcript.Blocks) == 0 {
		t.Fatal("expected /usage to append transcript block")
	}
	last := m.ui.Transcript.Blocks[len(m.ui.Transcript.Blocks)-1]
	if !strings.Contains(last.Body, "$0.0250") {
		t.Errorf("expected usage block to include cost, got:\n%s", last.Body)
	}

	// /export creates a file in workspace.
	_ = m.handlePromptInput("/export notes.md")
	if m.errorText != "" {
		t.Fatalf("unexpected export error: %s", m.errorText)
	}
	if _, err := os.Stat(filepath.Join(m.workspace, "notes.md")); err != nil {
		t.Fatalf("expected exported file notes.md: %v", err)
	}
}
