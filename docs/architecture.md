# System Architecture

Buddy Agent is structured around a decoupled client-server architecture over Unix domain sockets. The background daemon acts as the authoritative engine and shared resource host, while terminal interfaces act as non-blocking presentation projections.

```
┌─────────────────────────────────────────────────────────────┐
│                 TERMINAL CLIENTS (CLI / TUI)                │
│                                                             │
│   Interactive TUI (Bubble Tea v2) One-Shot / Headless CLI   │
│   • Virtualized Viewport          • text / json / stream    │
│   • Multiline Composer            • Signal Handler          │
│   • Slash / Ext / @-File Pickers  • Non-TTY Fallback        │
└──────────────────────────────┬──────────────────────────────┘
                               │ JSON-RPC 2.0 (NDJSON)
                               ▼
┌─────────────────────────────────────────────────────────────┐
│                 DAEMON & PROTOCOL BOUNDARY                  │
│                                                             │
│   Socket Manager & Listener       Session Manager           │
│   • Single-Instance File Lock     • Conversation Worker     │
│   • Peer Credential Check         • In-Memory Ring Buffer   │
│   • Event Multiplexer             • Approval State Machine  │
│   • Shared LSP Manager            • Checkpoint Manager      │
└──────────────────────────────┬──────────────────────────────┘
                               │
                               ▼
┌─────────────────────────────────────────────────────────────┐
│                 CORE RUNTIME & PERSISTENCE                  │
│                                                             │
│   Agent Engine (ReAct)            Tools & Subsystems        │
│   • Step Budget & Generation      • SQLite WAL + FTS5 Store │
│   • 3-Partition Memory Compactor  • Shadow-Git Checkpoints  │
│   • Native Providers (4)          • AST repo_map (PageRank) │
│   • Hooks & Permission Rules      • Sandboxed Bash & MCP    │
│   • Cost & Cache Telemetry        • Git Worktree Isolation  │
└─────────────────────────────────────────────────────────────┘
```

## Architectural Pillars

### 1. Client-Server Separation
* **The Daemon Owns Execution**: The background daemon manages worker goroutines, step execution budgets, LLM generation, tool execution, session whitelisting, shared LSP instances, checkpoints, and SQLite transactions.
* **The Client Presents State**: Terminal clients render streaming text deltas and tool lifecycle notifications. Clients can disconnect, crash, or detach without affecting background tasks.

### 2. Deterministic ReAct Loop
The agent engine executes an iterative Reason + Act loop:
1. **Context Assembly**: Constructs the model prompt using the 3-partition memory manager (system anchor, episodic state table, and working tail).
2. **Model Request**: Dispatches the prompt to the configured native provider (`auto`, `chat`, `responses`, `openai`, `anthropic`, `gemini`) using streaming HTTP protocols with multimodal image support and reasoning effort control.
3. **Hooks & Permissions**: Evaluates declarative rules (`internal/policy/rules.go`: `deny` → `ask` → `allow` → default `ask`) and executes trust-gated `PreToolUse` hooks (`internal/hooks`).
4. **Tool Execution**: Parses tool calls, executes tools (in Linux `bwrap`/seccomp or macOS Seatbelt sandboxes when restricted), and captures bounded stdout/stderr.
5. **Post-Edit Diagnostics & Hooks**: Runs `PostToolUse` hooks and, after successful file edits, appends concise LSP diagnostics (`Error`/`Warning`).
6. **Step Persistence**: Atomically commits the step, tool calls, token/cache usage, and results to the SQLite trajectory store.
7. **Termination Check**: Evaluates completion criteria or step limits to emit a final result or error.

### 3. Key Subsystems

* **Daemon-Shared LSP & Post-Edit Diagnostics (`internal/lsp`)**:
  A workspace-keyed `Manager` hosts persistent stdio language server processes shared across sessions on the daemon. It exposes four read-only, workspace-confined tools (`lsp_diagnostics`, `lsp_definition`, `lsp_references`, `lsp_hover`). `PostEditDiagnosticsFormatter` hooks into `agent.Engine.SetPostEditDiagnostics` so after successful file edits Buddy queries diagnostics for the modified paths and appends up to 20 formatted `Error`/`Warning` lines directly to the tool result.
* **AST Repository Map (`internal/repomap`)**:
  Builds an Aider-style structural map of the repository in pure Go (zero CGO). `extract.go` extracts top-level and exported symbols and identifier references; `rank.go` runs Personalized PageRank over the file reference graph to surface the most relevant definitions within a bounded token budget via the read-only `repo_map` tool.
* **Shadow-Git Checkpoints (`internal/checkpoint`)**:
  Each workspace gets an isolated bare shadow Git directory at `<stateDir>/snapshots/<sha256(absWorkspace)[:16]>` invoked exclusively via `GIT_DIR` and `GIT_WORK_TREE`. The user's own `.git` directory, index, and `HEAD` are never modified. Checkpoints power `/rewind` with targeted per-file restore (`code`, `chat`, or `both`) and diff previews.
* **Lifecycle Hooks (`internal/hooks`)**:
  Supports deterministic shell hooks for `SessionStart`, `UserPromptSubmit`, `PreToolUse`, `PostToolUse`, and `SubagentStop` loaded from `~/.buddy/hooks.json` and `<workspace>/.buddy/hooks.json`. Project hooks require explicit trust approval before running. Hook payloads are passed as JSON on stdin with bounded timeouts (default 10s, max 60s) and a 64 KiB output cap.
* **Custom Commands & Agents (`internal/ext`)**:
  Loads Markdown definitions with YAML-like frontmatter from `~/.buddy/commands/*.md` / `.buddy/commands/*.md` (reusable slash commands with `$ARGUMENTS` substitution) and `~/.buddy/agents/*.md` / `.buddy/agents/*.md` (custom subagent personas with model, effort, read-only, and tool allow/deny lists). Project definitions override global ones with the same name; project reads are confined via `os.OpenRoot(workspace)` and capped at 32 KiB.
* **Cost & Prompt-Cache Telemetry (`internal/cost`)**:
  `SessionTracker` accumulates per-turn input, output, cache-read, cache-write, and reasoning tokens plus generation duration to compute cache hit rates, live output tokens/second (`t/s`), and estimated USD cost against a built-in pricing table. Powers `/usage`, `/cost`, the TUI footer, and `buddy stats`.
* **Git Worktree Isolation (`internal/worktree`)**:
  Manages isolated sessions under `.buddy/worktrees/<name>` on branches `buddy/<name>` via `git worktree add/list/remove` with strict name sanitization and filtered environment execution. Copies relative regular files matching `.worktreeinclude` via `os.OpenRoot` without following symlinks or escaping the repository.
* **SQLite WAL, FTS5 Recall & Conversation Fork (`internal/persistence`)**:
  Uses pure-Go `modernc.org/sqlite` with WAL mode for concurrent reads and serialized writes. Turns are indexed into an FTS5 virtual table (`turns_fts`) via `AFTER INSERT` triggers, powering the read-only `recall_sessions` tool across the current workspace and cataloged workspaces (`~/.buddy/workspaces.db`). `ForkConversation` atomically clones a session, its provider profile, all turns, and its latest episodic snapshot under a new ID without mutating the source conversation.
* **Interactive PTY Shells (`internal/tools/pty_shell.go`)**:
  Registers `pty_start`, `pty_write`, `pty_read`, and `pty_kill` under non-read-only policies with `approval != "never"`, backed by a bounded ring buffer and clean process termination (stubbed on Windows via `pty_shell_windows.go`).
* **HTTP/REST/SSE Server & Messaging Gateway (`internal/cmd/serve`, `internal/gateway`)**:
  Exposes Buddy conversations over REST/SSE via `buddy serve`, with Telegram, Slack, and Discord gateway adapters and pairing code verification.
* **Linux Landlock Sandboxing (`internal/tools/subprocess/landlock_linux.go`)**:
  Applies kernel Landlock filesystem restrictions for sandboxed subprocess execution on Linux when available.

### 4. Pure Go Portability
* Built with zero CGO dependencies.
* Cross-compiles to standalone static binaries for Linux, macOS, and Windows.
* Uses `modernc.org/sqlite` for pure-Go embedded database operations.

### 5. Process Group Safety
* All child processes (bash commands and stdio MCP servers) run inside dedicated operating system process groups (`Setpgid: true` on POSIX, Job Objects on Windows).
* Termination uses a staged escalation sequence: `SIGTERM` followed by a 1.5-second grace period, then `SIGKILL` sent to the negative process group ID (`-PGID`).
