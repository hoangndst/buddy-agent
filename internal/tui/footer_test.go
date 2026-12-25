package tui

import (
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

func TestRenderFooterKeepsComposerAndStatusCompact(t *testing.T) {
	rows := RenderFooter(Footer{
		Width: 80, Height: 5, Queued: 2, Steering: 1, Composer: "› Ask Buddy anything…", State: "ready",
	})
	plain := ansi.Strip(strings.Join(rows, "\n"))
	for _, want := range []string{"2 queued · 1 steering", "Ctrl+E view pending", "Ask Buddy anything…", "●"} {
		if !strings.Contains(plain, want) {
			t.Errorf("footer missing %q: %q", want, plain)
		}
	}
}

func TestRenderStandardFooterPadsComposer(t *testing.T) {
	rows := RenderFooter(Footer{Width: 24, Height: 8, Standard: true, Composer: "› Ask Buddy anything…", State: "ready"})
	plain := strings.Split(ansi.Strip(strings.Join(rows, "\n")), "\n")
	if len(plain) < 4 || strings.TrimSpace(plain[0]) != "" || strings.TrimSpace(plain[2]) != "" || !strings.Contains(plain[1], "Ask Buddy") {
		t.Fatalf("standard composer is missing padding: %q", plain)
	}
}

func TestRenderEmergencyApprovalKeepsDecisionRow(t *testing.T) {
	rows := RenderFooter(Footer{Width: 10, Height: 1, Emergency: true, PendingApproval: true, ApprovalKeys: "1 3 4"})
	if len(rows) != 1 || rows[0] != "1 3 4" {
		t.Fatalf("emergency approval rows = %q", rows)
	}
}

func TestCompactStatusLine(t *testing.T) {
	for _, width := range []int{40, 80, 120} {
		for _, mode := range []string{"on-request", "yolo"} {
			rows := RenderFooter(Footer{Width: width, Height: 24, Standard: width >= 80, Composer: "draft", Policy: PolicyView{Approval: mode, Sandbox: "full-access", Network: "enabled"}, Model: "gpt-6-luna", Workspace: "/home/development/long-project-path/buddy", State: "running"})
			line := ansi.Strip(rows[len(rows)-1])
			if !strings.HasPrefix(line, "● gpt-6-luna · ") || !strings.Contains(line, "buddy · "+mode) || ansi.StringWidth(line) > width {
				t.Fatal(line)
			}
		}
	}
}

func TestPolicyScopeReflectsToolRestrictions(t *testing.T) {
	for _, tc := range []struct {
		p            PolicyView
		scope, shell string
	}{
		{PolicyView{"full-access", "always", "enabled", false}, "full-access", "Host shell"},
		{PolicyView{"full-access", "always", "disabled", true}, "workspace-write", "Bubblewrap required"},
		{PolicyView{"read-only", "on-request", "enabled", false}, "read-only", "launcher unavailable"},
		{PolicyView{"full-access", "never", "enabled", true}, "read-only", "Unavailable with approval never"},
	} {
		if got := tc.p.summary(80); !strings.HasPrefix(got, tc.scope) {
			t.Errorf("wrong scope: %q", got)
		}
		status := tc.p.Status("test", "/tmp", false)
		if !strings.Contains(status, tc.shell) || !strings.Contains(status, "Ctrl+C detaches") {
			t.Errorf("wrong status: %q", status)
		}
	}
}

func TestFooterReflectsBuddyRunState(t *testing.T) {
	for _, tc := range []struct {
		state string
		want  string
	}{
		{"running", "◆ On it"},
		{"awaiting_approval", "◆ I need your say-so"},
		{"restoring", "◆ Finding our place"},
		{"completed", "◆ Done"},
		{"failed", "◆ That run stopped"},
	} {
		t.Run(tc.state, func(t *testing.T) {
			got := strings.Join(RenderFooter(Footer{Width: 80, Height: 12, State: tc.state, ElapsedSeconds: 2, Standard: true}), "\n")
			if !strings.Contains(ansi.Strip(got), tc.want) {
				t.Fatalf("footer missing %q: %q", tc.want, ansi.Strip(got))
			}
		})
	}
}
func TestRenderShimmerMovesAcrossStatus(t *testing.T) {
	first := ansi.Strip(renderShimmer("On it", 0))
	next := ansi.Strip(renderShimmer("On it", 3))
	if first != "On it" || next != "On it" {
		t.Fatalf("shimmer changed status text: %q %q", first, next)
	}
	if renderShimmer("On it", 0) == renderShimmer("On it", 8) {
		t.Fatal("shimmer phase did not change styling")
	}
}

func TestWorkingAboveMultilineComposer(t *testing.T) {
	c := NewComposer(nil)
	if c.Editor.Styles().Cursor.Blink {
		t.Fatal("composer cursor should stay steady")
	}
	c.SetValue("first\nsecond\n\nlast", 100, 36)
	rows := RenderFooter(Footer{Width: 100, Height: 36, Standard: true, State: "running", ElapsedSeconds: 65, Composer: c.Editor.View()})
	plain := ansi.Strip(strings.Join(rows, "\n"))
	if strings.Count(plain, "›") != 1 || !strings.Contains(plain, "On it (1m 05s · esc to interrupt)") || strings.Index(plain, "On it") > strings.Index(plain, "› first") || !strings.HasPrefix(ansi.Strip(rows[4]), "  second") {
		t.Fatal(plain)
	}
	if rows[1] != "" {
		t.Fatal("missing gap after working status")
	}
	for _, row := range rows[2 : len(rows)-1] {
		if ansi.StringWidth(row) != 100 {
			t.Fatalf("wrong composer width %q", row)
		}
	}
}
