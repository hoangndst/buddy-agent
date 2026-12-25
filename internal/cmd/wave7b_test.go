package cmd

import (
	"bytes"
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/hoangndst/buddy-agent/internal/cmdutil"
	"github.com/hoangndst/buddy-agent/internal/config"
	"github.com/hoangndst/buddy-agent/internal/policy"
	"github.com/hoangndst/buddy-agent/internal/tui"
)

func TestRootCmd_RegistersDoctorAndWorktreeFlag(t *testing.T) {
	f := &cmdutil.Factory{
		IOStreams: &cmdutil.IOStreams{
			In:     strings.NewReader(""),
			Out:    &bytes.Buffer{},
			ErrOut: &bytes.Buffer{},
		},
		WorkDir:  func() (string, error) { return t.TempDir(), nil },
		UserHome: func() (string, error) { return t.TempDir(), nil },
		ConfigLoader: func() (*config.Config, error) {
			return &config.Config{Model: "test-model"}, nil
		},
	}

	root := NewRootCmd(f)

	doctorCmd, _, err := root.Find([]string{"doctor"})
	if err != nil || doctorCmd == nil || doctorCmd.Name() != "doctor" {
		t.Fatalf("expected doctor subcommand registered, got cmd=%v err=%v", doctorCmd, err)
	}

	wtFlag := root.Flags().Lookup("worktree")
	if wtFlag == nil {
		t.Fatal("expected --worktree flag on root command")
	}
	if wtFlag.Shorthand != "w" {
		t.Fatalf("expected -w shorthand, got %q", wtFlag.Shorthand)
	}
	if wtFlag.NoOptDefVal != "auto" {
		t.Fatalf("expected NoOptDefVal=auto, got %q", wtFlag.NoOptDefVal)
	}

	// Execute `buddy doctor` via rootCmd.
	var out bytes.Buffer
	f.IOStreams.Out = &out
	root = NewRootCmd(f)
	root.SetArgs([]string{"doctor"})
	root.SetOut(&out)
	root.SetErr(&bytes.Buffer{})
	if err := root.Execute(); err != nil {
		t.Fatalf("buddy doctor failed: %v", err)
	}
	if !strings.Contains(out.String(), "Provider") {
		t.Fatalf("expected doctor report output to contain Provider check, got:\n%s", out.String())
	}
}

func TestApplyWorktree_ExplicitAndAuto(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not available")
	}
	repo := t.TempDir()
	runGit := func(args ...string) {
		t.Helper()
		cmd := exec.Command("git", append([]string{"-c", "commit.gpgsign=false"}, args...)...)
		cmd.Dir = repo
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test",
			"GIT_AUTHOR_EMAIL=test@example.com",
			"GIT_COMMITTER_NAME=Test",
			"GIT_COMMITTER_EMAIL=test@example.com",
		)
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v failed: %v\n%s", args, err, out)
		}
	}
	runGit("init")
	if err := os.WriteFile(filepath.Join(repo, "README.md"), []byte("hello\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	runGit("add", "README.md")
	runGit("commit", "-m", "initial")

	t.Run("explicit name", func(t *testing.T) {
		var out bytes.Buffer
		f := &cmdutil.Factory{
			IOStreams: &cmdutil.IOStreams{Out: &out, ErrOut: &bytes.Buffer{}},
			WorkDir:   func() (string, error) { return repo, nil },
			ConfigLoader: func() (*config.Config, error) {
				return &config.Config{WorkspaceDir: repo}, nil
			},
		}
		if err := applyWorktree(context.Background(), f, "my-feature", outputFormatText); err != nil {
			t.Fatalf("applyWorktree failed: %v", err)
		}
		wd, err := f.WorkDir()
		if err != nil {
			t.Fatal(err)
		}
		if !strings.HasSuffix(wd, filepath.Join(".buddy", "worktrees", "my-feature")) {
			t.Fatalf("expected worktree path ending in .buddy/worktrees/my-feature, got %q", wd)
		}
		cfg, err := f.ConfigLoader()
		if err != nil {
			t.Fatal(err)
		}
		if cfg.WorkspaceDir != wd {
			t.Fatalf("expected cfg.WorkspaceDir=%q, got %q", wd, cfg.WorkspaceDir)
		}
		if !strings.Contains(out.String(), "buddy/my-feature") || !strings.Contains(out.String(), wd) {
			t.Fatalf("expected notice with path and branch, got %q", out.String())
		}
	})

	t.Run("auto name writes notice to stderr in json mode", func(t *testing.T) {
		var out, errOut bytes.Buffer
		f := &cmdutil.Factory{
			IOStreams: &cmdutil.IOStreams{Out: &out, ErrOut: &errOut},
			WorkDir:   func() (string, error) { return repo, nil },
			ConfigLoader: func() (*config.Config, error) {
				return &config.Config{WorkspaceDir: repo}, nil
			},
		}
		if err := applyWorktree(context.Background(), f, "auto", outputFormatJSON); err != nil {
			t.Fatalf("applyWorktree(auto) failed: %v", err)
		}
		wd, err := f.WorkDir()
		if err != nil {
			t.Fatal(err)
		}
		if !strings.Contains(wd, filepath.Join(".buddy", "worktrees", "session-")) {
			t.Fatalf("expected auto worktree path, got %q", wd)
		}
		if out.Len() != 0 {
			t.Fatalf("expected stdout empty in json mode, got %q", out.String())
		}
		if !strings.Contains(errOut.String(), wd) {
			t.Fatalf("expected stderr notice containing %q, got %q", wd, errOut.String())
		}
	})
}

func TestNativeTools_WebSearchNetworkGating(t *testing.T) {
	ws := t.TempDir()

	regDisabled := cmdutil.NativeTools(policy.Policy{Sandbox: "workspace-write", Approval: "on-request", Network: "disabled"}, ws, 4096, nil, nil)
	if _, ok := regDisabled.Get("web_search"); ok {
		t.Fatal("expected web_search absent when network is disabled")
	}

	regEnabled := cmdutil.NativeTools(policy.Policy{Sandbox: "workspace-write", Approval: "on-request", Network: "enabled"}, ws, 4096, nil, nil)
	if _, ok := regEnabled.Get("web_search"); !ok {
		t.Fatal("expected web_search registered when network is enabled")
	}
}

func TestSlashCommands_DoctorMemoryInitReview(t *testing.T) {
	ws := t.TempDir()
	home := t.TempDir()
	if err := os.WriteFile(filepath.Join(ws, "SOUL.md"), []byte("be helpful\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(ws, "AGENTS.md"), []byte("# Rules\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	skillDir := filepath.Join(ws, "skills", "demo-skill")
	if err := os.MkdirAll(skillDir, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(skillDir, "SKILL.md"), []byte("---\nname: demo-skill\ndescription: A demo skill\n---\nBody\n"), 0o644); err != nil {
		t.Fatal(err)
	}

	m := &conversationTUI{
		ctx:       context.Background(),
		workspace: ws,
		userHome:  home,
		ui:        tui.NewModel(tui.Header{Model: "test-model", Workspace: ws}),
		configLoader: func() (*config.Config, error) {
			return &config.Config{WorkspaceDir: ws, Model: "test-model"}, nil
		},
	}

	// /doctor
	if cmd := m.handlePromptInput("/doctor"); cmd != nil {
		t.Fatalf("expected /doctor to complete inline, got cmd")
	}
	if len(m.ui.Transcript.Blocks) == 0 {
		t.Fatal("expected /doctor to append a transcript block")
	}
	docBlock := m.ui.Transcript.Blocks[len(m.ui.Transcript.Blocks)-1]
	if docBlock.Kind != BlockSystemStatus || docBlock.Header != "Doctor" {
		t.Fatalf("unexpected /doctor block: %+v", docBlock)
	}
	if !strings.Contains(docBlock.Body, "Provider") {
		t.Fatalf("expected /doctor body to contain Provider check, got:\n%s", docBlock.Body)
	}

	// /memory
	if cmd := m.handlePromptInput("/memory"); cmd != nil {
		t.Fatalf("expected /memory to complete inline, got cmd")
	}
	memBlock := m.ui.Transcript.Blocks[len(m.ui.Transcript.Blocks)-1]
	if memBlock.Kind != BlockSystemStatus || memBlock.Header != "Memory" {
		t.Fatalf("unexpected /memory block: %+v", memBlock)
	}
	for _, want := range []string{"SOUL.md", "USER.md", "MEMORY.md", "AGENTS.md", "demo-skill"} {
		if !strings.Contains(memBlock.Body, want) {
			t.Fatalf("expected /memory body to contain %q, got:\n%s", want, memBlock.Body)
		}
	}

	// /init
	initCmd := m.handlePromptInput("/init")
	if initCmd == nil {
		t.Fatal("expected /init to emit a submit action")
	}
	initMsg, ok := initCmd().(tui.ActionMsg)
	if !ok || initMsg.Action.Kind != tui.ActionSubmitPrompt || !strings.Contains(initMsg.Action.Prompt, "AGENTS.md") {
		t.Fatalf("unexpected /init action: %#v", initMsg)
	}

	// /review (no base)
	revCmd := m.handlePromptInput("/review")
	if revCmd == nil {
		t.Fatal("expected /review to emit a submit action")
	}
	revMsg, ok := revCmd().(tui.ActionMsg)
	if !ok || revMsg.Action.Kind != tui.ActionSubmitPrompt || !strings.Contains(revMsg.Action.Prompt, "uncommitted") {
		t.Fatalf("unexpected /review action: %#v", revMsg)
	}

	// /review main
	revBaseCmd := m.handlePromptInput("/review main")
	if revBaseCmd == nil {
		t.Fatal("expected /review main to emit a submit action")
	}
	revBaseMsg, ok := revBaseCmd().(tui.ActionMsg)
	if !ok || revBaseMsg.Action.Kind != tui.ActionSubmitPrompt || !strings.Contains(revBaseMsg.Action.Prompt, "git diff main...HEAD") {
		t.Fatalf("unexpected /review main action: %#v", revBaseMsg)
	}
}
