# CLI Reference

`buddy-agent` provides a unified command-line interface with interactive conversation, one-shot and headless CI execution, git worktree isolation, usage telemetry, health diagnostics, background daemon management, and live session reattachment.

## Synopsis

```bash
buddy [flags] [task...]
buddy [command] [flags]
```

## Execution Modes

### 1. Interactive Conversation (Default)
Running `buddy` without arguments in an interactive terminal starts the Bubble Tea v2 terminal user interface:
```bash
buddy
```
* Starts a new multi-turn conversation.
* Communicates with the local background daemon over a Unix domain socket.
* Spawns the daemon automatically in the background if it is not already running.

### 2. Continue Previous Conversation
Resume the latest conversation in the active workspace directory:
```bash
buddy --continue
```
* Restores conversation transcript, turn history, and model profile from SQLite.
* Exits with an informative message if no conversation exists in the current workspace.

### 3. One-Shot & Headless Execution (`-p`/`--print`, `--output-format`)
Submit a single task without opening an interactive TUI:
```bash
buddy "Inspect the repository and run all unit tests"
buddy -p "Summarize recent changes" --output-format text
buddy -p "List all failing tests" --output-format json
buddy -p "Fix the build" --output-format stream-json
```
* `-p`, `--print <prompt>`: Run a single prompt non-interactively and print the result. Cannot be combined with positional task arguments or `--continue`.
* `--output-format text|json|stream-json` (default: `text`):
  * `text`: Streams human-readable output to stdout via the daemon (or in-process with `--standalone` or when `-i`/`--image` attachments are supplied).
  * `json`: Runs in-process and emits a single final JSON object containing `type` (`"result"`), `session_id`, `text`, `usage` (`prompt_tokens`, `completion_tokens`, `reasoning_tokens`, `total_tokens`), `is_error`, and optional `error`.
  * `stream-json`: Runs in-process and emits newline-delimited JSON (NDJSON) events for CI pipelines: `init`, `text_delta`, `reasoning_delta`, `tool_start`, `tool_result`, and final `result`.

### 4. Multimodal Image Attachments (`-i`/`--image`)
Attach one or more workspace-relative image files (`.png`, `.jpg`, `.jpeg`, `.webp`, `.gif`, validated by magic bytes, capped at 10 MiB each) to a one-shot task:
```bash
buddy -i screenshot.png -p "Explain the layout bug shown here"
```
* Supplying `-i`/`--image` runs the task in-process so image payloads are attached directly to the model request.
* In the interactive TUI, you can attach images inline with `@path/to/image.png`.

### 5. Isolated Git Worktree Mode (`-w`/`--worktree`)
Launch a session in an isolated git worktree under `.buddy/worktrees/<name>` on a new branch `buddy/<name>`:
```bash
buddy -w feature-x
buddy --worktree
```
* When `<name>` is omitted, Buddy generates a timestamped name (for example `session-20261225-132400`).
* If `<repoRoot>/.worktreeinclude` exists, matching relative regular files (such as `.env`) are copied into the new worktree using root-confined reads/writes (skipping symlinks, escapes, and `.git/`).

### 6. Standalone Mode
Execute entirely in-process without connecting to or spawning the background daemon:
```bash
buddy --standalone [task...]
```
* Uses an in-process conversation runtime and SQLite store.
* Tool calls still require approval when running in-process.

### 7. Import External Conversations (`buddy import`)
Import conversations from external coding-agent stores into Buddy's SQLite history:
```bash
buddy import [flags]
```

### Execution Policy

Choose a policy on the command line. For a review that can automatically read workspace files, use:

```bash
buddy --sandbox read-only --approval never --network disabled "Review the tests"
```

To approve edits and run isolated shell commands without tool networking on supported Linux or macOS systems, use:

```bash
buddy --sandbox workspace-write --approval on-request --network disabled "Update the tests"
```

`--yolo` selects full host filesystem and network access and runs tool calls without approval prompts. It cannot be combined with `--sandbox`, `--approval`, or `--network`; it also cannot be used with `buddy resume`, which keeps the resumed session's existing policy. Project MCP configuration still requires its normal project trust approval.

| Flag | Default | Behavior |
|---|---|---|
| `--sandbox` | `full-access` | `read-only` allows native reads, listings and search. `workspace-write` adds native file writes and edits. `full-access` permits host tools when the other settings allow them. |
| `--approval` | `always` | `always` uses the existing approval flow. `on-request` automatically allows native reads, listings and searches. `never` allows only those read operations and never prompts. `yolo` is reserved for `--yolo`. |
| `--network` | `enabled` | `disabled` removes tools capable of arbitrary network access. The model provider still receives requests and can receive file contents. |

Delegated work requires approval and inherits the parent tool restrictions. Native file tools use workspace-rooted paths. Writes replace regular files and can change inode identity. Buddy continues writing its own history and runtime state.

#### Restricted Bash (Linux Bubblewrap & macOS Seatbelt)

On **Linux** (amd64 and arm64), restricted Bash requires `/usr/bin/bwrap`, user namespaces, seccomp, mount metadata, and a compatible system layout:
- `read-only` mounts the project at `/workspace` without write access. `workspace-write` makes changes there visible to the host. With `full-access --network disabled`, Bash uses the writable workspace sandbox too.
- Each command starts with a private temporary directory and home, a fixed search path, and selected read-only system tools and libraries.
- Disabled networking uses a separate network namespace and denies new sockets.
- Before each launch, Buddy rejects nested mounts, hard-linked regular files, and special files inside the workspace.

On **macOS**, restricted Bash uses Seatbelt (`sandbox-exec`) with a generated SBPL profile:
- `read-only` permits system library/binary reads and workspace reads while denying workspace and temp writes.
- `workspace-write` adds read and write access to the workspace, `/private/tmp`, and `/private/var/folders` (for shell heredocs and temp-file readbacks).
- `network disabled` emits `(deny network*)`.

On both platforms, if the sandbox launcher is missing or unsupported, restricted sessions omit Bash. If sandbox setup fails, the command fails without retrying on the host. The `never` approval mode always omits Bash. Restricted modes exclude MCP servers and dedicated memory and skill writers.

Use the same settings with `--continue` and when reopening a saved conversation. Buddy rejects a mismatch. One-shot `buddy resume` uses the flags supplied at resume time. An existing daemon must advertise policy support.

### Interactive Policy and Approvals

The conversation footer shows the effective tool scope, approval mode, and configured tool network setting when space permits. Use `/status` to see the workspace, model, runtime, Ctrl+C behavior, configured sandbox, tool restrictions, and Bash/MCP availability.

Review the command or arguments before choosing `1` to allow once or `3` to deny. When offered, `2` allows the exact Bash command or the selected native read tool across paths for this session. Use `4` to inspect or edit the JSON, especially when the preview ends in an ellipsis. Enter approves the edited arguments once, Shift+Enter inserts a newline, and Esc returns to the card.

### Tool Approval

With the default policy, one-shot tasks, standalone execution, local fallback, and attached one-shot sessions ask before each registered tool call, including reads and child-agent calls. Review the tool and arguments. Type `y` or `yes` and press Enter to allow one call. The default is denial.

Both input and output must be terminals for this prompt. Piped prompts, redirected output, and line-mode conversations cannot grant tool approval.

A one-shot daemon request expires after 15 minutes. Detaching or transferring control denies an outstanding request. New calls without a controller are denied. Interactive conversations retain their existing reconnect window and session approval options.

---

## Global Flags

| Flag | Type | Default | Description |
| :--- | :--- | :--- | :--- |
| `--standalone` | bool | `false` | Run in-process without daemon connection or spawning. |
| `--socket` | string | `""` | Path to custom Unix domain socket (default: platform default). |
| `--continue` | bool | `false` | Resume the latest conversation in the active workspace. |
| `-p`, `--print` | string | `""` | Run a single prompt non-interactively and print the result. |
| `--output-format` | string | `text` | Headless output format: `text`, `json`, or `stream-json`. |
| `-i`, `--image` | strings | `nil` | Attach workspace-relative image file(s) (`png`, `jpg`, `webp`, `gif`). |
| `-w`, `--worktree` | string | `""` | Run in an isolated git worktree under `.buddy/worktrees/<name>`. |
| `--sandbox` | string | `full-access` | Tool filesystem policy (`read-only`, `workspace-write`, `full-access`). |
| `--approval` | string | `always` | Tool approval mode (`always`, `on-request`, `never`). |
| `--network` | string | `enabled` | Tool network access (`disabled`, `enabled`). |
| `--yolo` | bool | `false` | Full host access with no tool approval prompts. |

---

## Subcommands

### `buddy stats`
Show session token usage and estimated cost statistics from the SQLite trajectory store (read-only):

```bash
buddy stats [flags]
```

Flags:
* `--days int` (default: `30`): Include sessions updated within the last N days (`0` for all time).
* `--models`: Show per-model breakdown (`MODEL`, `SESSIONS`, `TURNS`, `INPUT`, `OUTPUT`, `EST. COST`).
* `--all`: Aggregate statistics across all workspaces registered in `~/.buddy/workspaces.db`.

### `buddy doctor`
Run local environment health checks and print an aligned status checklist (`✓` ok, `!` warn, `✗` fail, `·` info):

```bash
buddy doctor
```

Checks:
* Provider, API key, base URL, `BUDDY_API_TYPE`, and model configuration.
* OS sandbox availability (Linux `bwrap`/seccomp or macOS `sandbox-exec`).
* Local CLI tools (`git`, `rg`).
* Language servers on `PATH` (`gopls`, `typescript-language-server`, `pyright-langserver`, `rust-analyzer`, `clangd`).
* SQLite workspace database integrity (`PRAGMA quick_check(1)`).
* Permission rules (`allow` / `ask` / `deny` counts from global and local policy files).
* Project hooks and MCP config presence/trust status.
* Custom commands and agents loaded from `.buddy/commands/*.md` and `.buddy/agents/*.md`.

### `buddy daemon start`
Start the background daemon process.

```bash
buddy daemon start [flags]
```

Flags:
* `--foreground`: Run the daemon in the foreground instead of detaching.
* `--socket string`: Override the Unix domain socket path.

### `buddy attach`
Attach to a running or completed session on the daemon.

```bash
buddy attach <session-id> [flags]
```

* Replays buffered session events from the in-memory ring buffer.
* Connects as a primary controller or read-only observer.
* Detach at any time using `Ctrl+D` without interrupting active background execution.

### `buddy resume`
Resume an interrupted or failed task execution from the SQLite trajectory store.

```bash
buddy resume [session-id]
```

* Rebuilds engine state and memory partitions from the latest durable snapshot.
* Resumes execution at the next pending step.

Other subcommand groups include `buddy mcp` (manage/trust MCP servers, plus `buddy mcp login <server>` for OAuth2 PKCE login), `buddy hooks` (`list`, `trust`, `untrust`), `buddy worktree` (`list`, `remove [--force]`), `buddy cron` (`add`, `list`, `pause`, `resume`, `remove`), `buddy session`, and `buddy doc`.

### `buddy hooks`
Inspect and manage trust for project lifecycle hooks:
```bash
buddy hooks list
buddy hooks trust
buddy hooks untrust
```

### `buddy worktree`
List and clean up isolated git worktrees under `.buddy/worktrees/`:
```bash
buddy worktree list
buddy worktree remove <name> [--force]
```

### `buddy cron`
Manage scheduled automation jobs stored in `~/.buddy/cron.json`:
```bash
buddy cron add "<5-field-cron>" "<prompt>"
buddy cron list
buddy cron pause <id>
buddy cron resume <id>
buddy cron remove <id>
```

### `buddy mcp login <server>`
Run an OAuth2 PKCE S256 loopback login flow (with RFC 8414 / OpenID metadata discovery when configured) for an HTTP MCP server and store credentials in `~/.buddy/mcp-oauth.json` (`0600`):
```bash
buddy mcp login <server>
```

### `buddy gateway`
Manage messaging gateway sender pairings stored in `~/.buddy/gateway-pairing.json`:
```bash
buddy gateway pair <code>
buddy gateway list
buddy gateway revoke <platform> <sender_id>
```

### `buddy serve`
Start the HTTP/REST/SSE server gateway (default loopback `127.0.0.1:7337` with auto-generated bearer token unless configured):
```bash
buddy serve --addr 127.0.0.1:7337
```
When platform credentials are set in the environment (`BUDDY_TELEGRAM_BOT_TOKEN` with optional `BUDDY_TELEGRAM_SECRET_TOKEN`, `BUDDY_DISCORD_BOT_TOKEN`, or `BUDDY_SLACK_BOT_TOKEN` + `BUDDY_SLACK_SIGNING_SECRET`), `buddy serve` mounts `/webhooks/telegram`, `/webhooks/discord`, and `/webhooks/slack` and routes verified messages from paired senders to conversations.

### Headless Multi-Turn & Auto-Commit Flags
- `--input-format stream-json`: read NDJSON lines of `{"prompt":"..."}` from stdin for continuous multi-turn headless sessions.
- `--auto-commit`: automatically create a git commit after a successful one-shot task when tracked files are modified.

## Tool Environment

Unrestricted Bash and stdio MCP servers inherit only these environment variables when present in the caller's environment:

- Command lookup and user directories: `PATH`, `HOME`, `USER`, `LOGNAME`, `USERPROFILE`, `USERNAME`, `SYSTEMROOT`, `WINDIR`, and `PATHEXT`.
- Locale and terminal settings: `LANG`, `LC_ALL`, `LC_CTYPE`, `TERM`, and `TZ`.
- Temporary directories: `TMPDIR`, `TMP`, and `TEMP`.

Commands relying on exported API keys, proxy settings, or custom variables may need adjustment. Explicit MCP server environment settings still apply after filtering. Review project MCP files before [approving them](mcp.md#project-approval) with `buddy mcp trust`.
