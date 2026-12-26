package cmdutil

import (
	"context"
	"sync"
	"time"

	"github.com/hoangndst/buddy-agent/internal/lsp"
	"github.com/hoangndst/buddy-agent/internal/memory"
	"github.com/hoangndst/buddy-agent/internal/persistence"
	"github.com/hoangndst/buddy-agent/internal/policy"
	"github.com/hoangndst/buddy-agent/internal/repomap"
	"github.com/hoangndst/buddy-agent/internal/tools"
	"github.com/hoangndst/buddy-agent/internal/tools/subprocess"
)

// NativeTools makes unavailable capabilities absent from both the model schema
// and the registry cloned by child agents.
func NativeTools(p policy.Policy, workspace string, limit int, env []string, mem *memory.Manager) *tools.Registry {
	reg, _, _ := NativeToolsWithCleanup(p, workspace, limit, env, mem)
	return reg
}

// NativeToolsWithCleanup registers policy-filtered native tools and returns a
// cleanup function that closes the BackgroundShellManager and shuts down any
// locally-created lsp.Manager.
func NativeToolsWithCleanup(p policy.Policy, workspace string, limit int, env []string, mem *memory.Manager) (*tools.Registry, func(), error) {
	reg := tools.NewRegistry(limit)
	p = p.Defaults()
	reg.Register(tools.NewReadFileTool(workspace))
	reg.Register(tools.NewListDirectoryTool(workspace))
	reg.Register(tools.NewSearchFilesTool(workspace))
	reg.Register(tools.NewGlobTool(workspace))
	reg.Register(tools.NewTodoWriteTool(nil))
	if p.Network == "enabled" {
		reg.Register(tools.NewWebFetchTool())
		reg.Register(tools.NewWebSearchTool())
	}
	if mem != nil {
		reg.Register(memory.NewLoadSkillTool(mem))
	}
	var lspMgr *lsp.Manager
	if workspace != "" {
		// Register standalone workspace-confined read-only LSP tools without spawning
		// a background idle-reaper goroutine. Daemon workers overwrite these with the
		// daemon-shared warm lsp.Manager.
		lspMgr = lsp.NewManager(lsp.ManagerConfig{IdleTimeout: -1})
		lsp.RegisterTools(reg, lspMgr, workspace)
		reg.Register(repomap.NewRepoMapTool(workspace))
		reg.Register(tools.NewGitStatusTool(workspace))
		reg.Register(tools.NewGitDiffTool(workspace))
	}
	if p.Sandbox != "read-only" && p.Approval != "never" {
		reg.Register(tools.NewWriteFileTool(workspace))
		reg.Register(tools.NewEditFileTool(workspace))
		reg.Register(tools.NewNotebookEditTool(workspace))
		reg.Register(tools.NewApplyPatchTool(workspace))
		if workspace != "" {
			reg.Register(tools.NewGitCommitTool(workspace))
		}
	}
	var bgMgr *tools.BackgroundShellManager
	if p.Approval != "never" && (p.ExternalTools() || subprocess.SandboxInstalled()) {
		bgMgr = tools.NewBackgroundShellManager(
			workspace,
			tools.WithBackgroundPolicy(p),
			tools.WithBackgroundMaxOutputBytes(limit),
			tools.WithBackgroundEnv(env),
		)
		reg.Register(tools.NewBashTool(
			workspace,
			time.Minute,
			tools.WithShellPolicy(p),
			tools.WithMaxOutputBytes(limit),
			tools.WithEnv(env),
			tools.WithBackgroundManager(bgMgr),
		))
		reg.Register(tools.NewBashOutputTool(bgMgr))
		reg.Register(tools.NewBashKillTool(bgMgr))
	}
	var ptyMgr *tools.PTYShellManager
	if p.Approval != "never" && p.Sandbox != "read-only" {
		ptyMgr = tools.NewPTYShellManager(
			workspace,
			tools.WithPTYPolicy(p),
			tools.WithPTYEnv(env),
		)
		reg.Register(tools.NewPTYStartTool(ptyMgr))
		reg.Register(tools.NewPTYWriteTool(ptyMgr))
		reg.Register(tools.NewPTYReadTool(ptyMgr))
		reg.Register(tools.NewPTYKillTool(ptyMgr))
	}
	if p.ExternalTools() {
		reg.Register(tools.NewSaveMemoryTool(mem))
		reg.Register(tools.NewCreateSkillTool(mem))
		if mem != nil {
			reg.Register(memory.NewManageSkillTool(mem))
		}
	}
	var once sync.Once
	cleanup := func() {
		once.Do(func() {
			if ptyMgr != nil {
				_ = ptyMgr.Close()
			}
			if bgMgr != nil {
				_ = bgMgr.Close()
			}
			if lspMgr != nil {
				ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
				defer cancel()
				_ = lspMgr.Shutdown(ctx)
			}
		})
	}
	return reg, cleanup, nil
}

// RegisterRecallTool registers the read-only FTS5 cross-session recall tool when a store is available.
func RegisterRecallTool(reg *tools.Registry, store persistence.Store, catalog *persistence.WorkspaceCatalog) {
	if reg == nil || store == nil {
		return
	}
	reg.Register(persistence.NewRecallSessionsTool(store, catalog))
}
