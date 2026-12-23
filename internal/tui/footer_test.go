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
	for _, want := range []string{"2 queued · 1 steering", "Ask Buddy anything…", "Connected"} {
		if !strings.Contains(plain, want) {
			t.Errorf("footer missing %q: %q", want, plain)
		}
	}
}

func TestRenderStandardFooterFramesComposer(t *testing.T) {
	rows := RenderFooter(Footer{Width: 24, Height: 8, Standard: true, Composer: "› Ask Buddy anything…", State: "ready"})
	plain := strings.Split(ansi.Strip(strings.Join(rows, "\n")), "\n")
	if len(plain) < 4 || !strings.HasPrefix(plain[0], "────────────────") || !strings.HasPrefix(plain[2], "────────────────") {
		t.Fatalf("standard composer is not framed by separators: %q", plain)
	}
}

func TestRenderEmergencyApprovalKeepsDecisionRow(t *testing.T) {
	rows := RenderFooter(Footer{Width: 10, Height: 1, Emergency: true, PendingApproval: true, ApprovalKeys: "1 3 4"})
	if len(rows) != 1 || rows[0] != "1 3 4" {
		t.Fatalf("emergency approval rows = %q", rows)
	}
}

func TestRecoveryNoticeDoesNotMarkConnectionAsNeedingAttention(t *testing.T) {
	rows := RenderFooter(Footer{Width: 80, Height: 5, Composer: "› Ask Buddy anything…", Notice: "Restored saved history; some live activity details may be missing."})
	plain := ansi.Strip(strings.Join(rows, "\n"))
	if !strings.Contains(plain, "Restored saved history") || strings.Contains(plain, "Needs attention") {
		t.Fatalf("recovery notice was presented as an error: %q", plain)
	}
}

func TestPolicyFooterAtNormalAndCompactWidths(t *testing.T) {
	p := PolicyView{Sandbox: "workspace-write", Approval: "on-request", Network: "disabled", RestrictedShell: true}
	for _, width := range []int{40, 80, 120} {
		rows := RenderFooter(Footer{Width: width, Height: 24, Standard: width >= 80, Composer: "draft", Policy: p, Standalone: true, State: "running"})
		plain := ansi.Strip(strings.Join(rows, "\n"))
		for _, want := range []string{"draft", "workspace-write", "on-request", "net off", "Standalone"} {
			if !strings.Contains(plain, want) {
				t.Fatalf("at %d missing %q in %q", width, want, plain)
			}
		}
		if strings.Contains(plain, "detach") || width >= 80 && (!strings.Contains(plain, "Ctrl+C stop") || !strings.Contains(plain, "/status")) {
			t.Fatalf("standalone footer %q", plain)
		}
		for _, row := range rows {
			if ansi.StringWidth(row) > width {
				t.Fatalf("overflow: %q", row)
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

func TestRenderShimmerMovesAcrossWorkingLabel(t *testing.T) {
	first := ansi.Strip(renderShimmer("Working…", 0))
	next := ansi.Strip(renderShimmer("Working…", 3))
	if first != "Working…" || next != "Working…" {
		t.Fatalf("shimmer changed status text: %q %q", first, next)
	}
	if renderShimmer("Working…", 0) == renderShimmer("Working…", 3) {
		t.Fatal("shimmer phase did not change styling")
	}
}
