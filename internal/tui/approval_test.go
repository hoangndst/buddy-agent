package tui

import (
	"strings"
	"testing"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
)

func TestApprovalModalRequiresVisibleDecisionKeys(t *testing.T) {
	request := ApprovalRequest{Tool: "bash", ArgumentsJSON: `{"command":"go test ./..."}`, AllowSession: true}
	modal := NewApprovalModal(request.ArgumentsJSON, 6, 1)
	if got := modal.ActionRow(request, 6); got == "1 2 3 4" {
		t.Fatalf("unavailable action row was shown at width 6: %q", got)
	}
	if choice, done, _ := modal.HandleKey(tea.KeyPressMsg{Text: "1", Code: '1'}, request); done || choice != nil {
		t.Fatalf("approval accepted a hidden key at width 6: %+v", choice)
	}
	modal.Resize(7, 1)
	if got := modal.ActionRow(request, 7); !strings.HasPrefix(got, "3 Deny") {
		t.Fatalf("compact action row at width 7 = %q", got)
	}
	if choice, done, _ := modal.HandleKey(tea.KeyPressMsg{Text: "3", Code: '3'}, request); !done || choice.Decision != ApprovalDeny {
		t.Fatalf("visible deny key was not accepted: %+v done=%t", choice, done)
	}
	request.Tool = "write_file"
	request.AllowSession = false
	modal.Resize(4, 1)
	if choice, done, _ := modal.HandleKey(tea.KeyPressMsg{Text: "1", Code: '1'}, request); done || choice != nil {
		t.Fatalf("approval accepted keys that do not fit at width 4: %+v", choice)
	}
	modal.Resize(5, 1)
	if got := modal.ActionRow(request, 5); !strings.HasPrefix(got, "3") {
		t.Fatalf("non-session compact action row at width 5 = %q", got)
	}
}

func TestApprovalModalKeepsActionsVisibleAtCompactSizes(t *testing.T) {
	request := ApprovalRequest{Tool: "bash", TurnID: "turn-1", ArgumentsJSON: `{"command":"go test ./..."}`, AllowSession: true}
	modal := NewApprovalModal(request.ArgumentsJSON, 40, 12)
	for _, size := range []struct{ width, height int }{{80, 12}, {40, 6}, {40, 2}, {40, 1}} {
		view := modal.View(request, size.width, size.height)
		if size.height < 6 && !strings.Contains(view, "Resize") {
			t.Fatal(view)
		}
		if size.height >= 6 && !strings.Contains(ansi.Strip(view), "1 2 3 4") && !strings.Contains(ansi.Strip(view), "1. Allow once") {
			t.Errorf("%dx%d approval view hid decision keys: %q", size.width, size.height, view)
		}
		if len(strings.Split(view, "\n")) > size.height {
			t.Errorf("%dx%d approval view exceeded height: %q", size.width, size.height, view)
		}
		for _, line := range strings.Split(view, "\n") {
			if width := ansi.StringWidth(line); width > size.width {
				t.Errorf("%dx%d approval line exceeded width (%d): %q", size.width, size.height, width, line)
			}
		}
	}
}

func TestApprovalModalShowsSafeBashCommandAndScope(t *testing.T) {
	request := ApprovalRequest{Tool: "bash", TurnID: "turn-1", ArgumentsJSON: `{"command":"printf 'hello\\nworld'"}`, AllowSession: true}
	modal := NewApprovalModal(request.ArgumentsJSON, 80, 12)
	view := ansi.Strip(modal.View(request, 80, 12))
	command := "$ printf 'hello\\nworld'"
	if !strings.Contains(view, command) {
		t.Fatalf("approval preview omitted actual command %q: %q", command, view)
	}
	if !strings.Contains(view, "1. Allow once") || !strings.Contains(view, "Same command this session") {
		t.Fatalf("approval scope was unclear: %q", view)
	}
	if strings.Contains(view, `{"command":`) {
		t.Fatalf("bash command was duplicated as raw JSON: %q", view)
	}

	request.ArgumentsJSON = `{"command":"echo first\\nsecond"}`
	modal.Resize(40, 12)
	view = ansi.Strip(modal.View(request, 40, 6))
	if !strings.Contains(view, "$ echo first\\nsecond") {
		t.Fatalf("compact approval omitted command preview: %q", view)
	}
	if !strings.Contains(view, "Same command this session") {
		t.Fatalf("compact approval omitted session scope: %q", view)
	}
}

func TestApprovalModalExplainsReadToolSessionScope(t *testing.T) {
	request := ApprovalRequest{Tool: "read_file", ArgumentsJSON: `{"path":"src/main.go"}`, AllowSession: true}
	modal := NewApprovalModal(request.ArgumentsJSON, 80, 12)
	view := ansi.Strip(modal.View(request, 80, 12))
	if !strings.Contains(view, "This read tool on any path this session") {
		t.Fatalf("read-tool session scope was unclear: %q", view)
	}
}

func TestApprovalModalTruncatesLongCommandWithInspectCue(t *testing.T) {
	request := ApprovalRequest{Tool: "bash", ArgumentsJSON: `{"command":"echo this is a very long command with enough text to exceed the approval card width"}`}
	modal := NewApprovalModal(request.ArgumentsJSON, 40, 12)
	view := ansi.Strip(modal.View(request, 40, 12))
	if !strings.Contains(view, "… press 4 to inspect") {
		t.Fatalf("truncated command lacked an inspect cue: %q", view)
	}
}

func TestApprovalModalResizeCannotApproveHiddenEditor(t *testing.T) {
	request := ApprovalRequest{Tool: "write_file", ArgumentsJSON: `{"path":"important.txt"}`}
	modal := NewApprovalModal(request.ArgumentsJSON, 40, 12)
	approvalKey(t, modal, tea.KeyPressMsg{Text: "4", Code: '4'}, request)
	if !modal.Editing() {
		t.Fatal("edit action did not open the argument editor")
	}
	modal.Resize(10, 1)
	if got := ansi.Strip(modal.View(request, 10, 1)); !strings.Contains(got, "Resize") {
		t.Fatalf("hidden editor did not explain the resize requirement: %q", got)
	}
	for _, key := range []tea.KeyPressMsg{{Code: tea.KeyEnter}, {Text: "1", Code: '1'}} {
		if choice, done, _ := modal.HandleKey(key, request); done || choice != nil {
			t.Fatalf("hidden editor accepted an approval key: %+v", choice)
		}
	}
	if !modal.Editing() {
		t.Fatal("blocked approval key unexpectedly exited edit mode")
	}
	approvalKey(t, modal, tea.KeyPressMsg{Code: tea.KeyEscape}, request)
	if modal.Editing() {
		t.Fatal("Esc did not leave hidden edit mode")
	}
}

func TestApprovalModalEditsJSONArguments(t *testing.T) {
	request := ApprovalRequest{Tool: "write_file", ArgumentsJSON: `{"path":"old.go"}`}
	modal := NewApprovalModal(request.ArgumentsJSON, 80, 24)
	approvalKey(t, modal, tea.KeyPressMsg{Text: "4", Code: '4'}, request)
	if !modal.Editor.Focused() {
		t.Fatal("argument editor is not focused")
	}
	modal.Editor.CursorEnd()
	for range len(modal.Editor.Value()) {
		approvalKey(t, modal, tea.KeyPressMsg{Code: tea.KeyBackspace}, request)
	}
	for _, ch := range `{"path":"new.go"}` {
		approvalKey(t, modal, tea.KeyPressMsg{Text: string(ch), Code: ch}, request)
	}
	choice, done, _ := approvalKey(t, modal, tea.KeyPressMsg{Code: tea.KeyEnter}, request)
	if !done || choice.Decision != ApprovalAllowOnce || choice.EditedArgumentsJSON == "" || !strings.Contains(choice.EditedArgumentsJSON, "new.go") {
		t.Fatalf("edited approval = %+v, done=%t", choice, done)
	}
	modal.Editor.SetValue("[")
	choice, done, _ = approvalKey(t, modal, tea.KeyPressMsg{Code: tea.KeyEnter}, request)
	if done || choice != nil || modal.Error() == "" {
		t.Fatalf("invalid arguments were accepted: choice=%+v done=%t err=%q", choice, done, modal.Error())
	}
}

func TestApprovalModalShiftEnterInsertsNewline(t *testing.T) {
	request := ApprovalRequest{Tool: "write_file", ArgumentsJSON: `{"path":"old.go"}`}
	modal := NewApprovalModal(request.ArgumentsJSON, 80, 24)
	approvalKey(t, modal, tea.KeyPressMsg{Text: "4", Code: '4'}, request)

	_, done, _ := approvalKey(t, modal, tea.KeyPressMsg{Code: tea.KeyEnter, Mod: tea.ModShift}, request)
	if done {
		t.Fatal("Shift+Enter submitted the approval")
	}
	if got := modal.Editor.Value(); !strings.Contains(got, "\n") {
		t.Fatalf("Shift+Enter did not insert a newline: %q", got)
	}
	choice, done, _ := approvalKey(t, modal, tea.KeyPressMsg{Code: tea.KeyEnter}, request)
	if !done || choice == nil || choice.Decision != ApprovalAllowOnce {
		t.Fatalf("normal Enter did not submit approval: choice=%+v done=%t", choice, done)
	}
}

func TestApprovalModalReceivesPastedJSON(t *testing.T) {
	request := ApprovalRequest{Tool: "write_file", ArgumentsJSON: "{}"}
	modal := NewApprovalModal("", 80, 24)
	approvalKey(t, modal, tea.KeyPressMsg{Text: "4", Code: '4'}, request)
	modal.UpdateEditor(tea.PasteMsg{Content: `{"path":"pasted.go"}`})
	if got := modal.Editor.Value(); got != `{"path":"pasted.go"}` {
		t.Fatalf("pasted JSON = %q", got)
	}
	choice, done, _ := approvalKey(t, modal, tea.KeyPressMsg{Code: tea.KeyEnter}, request)
	if !done || choice == nil || choice.EditedArgumentsJSON != `{"path":"pasted.go"}` {
		t.Fatalf("pasted JSON choice = %+v done=%t", choice, done)
	}
}

func approvalKey(t *testing.T, modal *ApprovalModal, msg tea.KeyPressMsg, request ApprovalRequest) (*ApprovalChoice, bool, tea.Cmd) {
	t.Helper()
	return modal.HandleKey(msg, request)
}

func TestApprovalResizeBlocksHiddenCommand(t *testing.T) {
	req := ApprovalRequest{Tool: "bash", AllowSession: true, ArgumentsJSON: `{"command":"echo first\nsecond\u001b[31m\u202e and much longer than forty characters"}`}
	m := NewApprovalModal(req.ArgumentsJSON, 40, 4)
	if got := m.View(req, 40, 2); !strings.Contains(got, "Resize to inspect") || strings.ContainsAny(got, "\x1b\u202e") || !strings.Contains(got, `\nsecond`) {
		t.Fatal(got)
	}
	for _, k := range "12ya" {
		if _, done, _ := m.HandleKey(tea.KeyPressMsg{Code: k, Text: string(k)}, req); done {
			t.Fatal("approved hidden arguments")
		}
	}
}

func TestApprovalMenuWithoutSessionGrant(t *testing.T) {
	req := ApprovalRequest{Tool: "write_file", ArgumentsJSON: "{}"}
	m := NewApprovalModal("{}", 80, 24)
	view := ansi.Strip(m.View(req, 80, 12))
	if !strings.Contains(view, "3. Deny") || !strings.Contains(view, "4. Edit arguments") {
		t.Fatal(view)
	}
	if _, done, _ := m.HandleKey(tea.KeyPressMsg{Code: '2', Text: "2"}, req); done {
		t.Fatal("accepted hidden session shortcut")
	}
	m.HandleKey(tea.KeyPressMsg{Code: tea.KeyDown}, req)
	choice, done, _ := m.HandleKey(tea.KeyPressMsg{Code: tea.KeyEnter}, req)
	if !done || choice == nil || choice.Decision != ApprovalDeny {
		t.Fatal("Enter did not deny the selected request")
	}
}

func TestApprovalOption5NarrowLabelAndActionRow(t *testing.T) {
	req := ApprovalRequest{
		Tool:             "bash",
		ArgumentsJSON:    `{"command":"go test ./..."}`,
		AllowSession:     true,
		SuggestedPattern: "go test *",
	}
	if full := fullApprovalActions(req); !strings.Contains(full, "5 Always allow") {
		t.Fatalf("fullApprovalActions missing option 5: %q", full)
	}
	if compact := compactApprovalActions(req); !strings.Contains(compact, "5") {
		t.Fatalf("compactApprovalActions missing option 5: %q", compact)
	}
	m := NewApprovalModal(req.ArgumentsJSON, 40, 14)
	view := ansi.Strip(m.View(req, 40, 14))
	if !strings.Contains(view, "5. Always allow") {
		t.Fatalf("narrow approval view relabeled option 5:\n%s", view)
	}
	if strings.Contains(view, "5. Same cmd (sess)") {
		t.Fatalf("narrow approval view erroneously showed 'Same cmd (sess)' for option 5:\n%s", view)
	}
}
