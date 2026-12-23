# CLI Reference

`buddy-agent` provides a unified command-line interface with interactive conversation, one-shot task execution, background daemon management, and live session reattachment.

## Synopsis

```bash
buddy [flags] [task...]
buddy [command] [flags]
```

## Execution Modes

### 1. Interactive Conversation (Default)
Running `buddy` without arguments in an interactive terminal starts the Bubble Tea terminal user interface:
```bash
buddy
```
* Starts a new multi-turn conversation.
* Communicates with the local background daemon over Unix domain socket.
* Spawns the daemon automatically in the background if it is not already running.

### 2. Continue Previous Conversation
Resume the latest conversation in the active workspace directory:
```bash
buddy --continue
```
* Restores conversation transcript, turn history, and model profile from SQLite.
* Exits with an informative message if no conversation exists in the current workspace.

### 3. One-Shot Task Execution
Submit a single task and stream events to stdout:
```bash
buddy "Inspect the repository and run all unit tests"
```
* Submits task to the daemon or executes in-process if `--standalone` is passed.
* Stream events render to stdout and exit upon completion.

### 4. Standalone Mode
Execute entirely in-process without connecting to or spawning the background daemon:
```bash
buddy --standalone [task...]
```
* Uses an in-process conversation runtime and SQLite store.
* Tool calls still require approval when running in-process.

### Execution policy

Choose a policy on the command line. For a review that can automatically read workspace files, use

```bash
buddy --sandbox read-only --approval never --network disabled "Review the tests"
```

To approve edits and run isolated shell commands without tool networking on supported Linux systems, use

```bash
buddy --sandbox workspace-write --approval on-request --network disabled "Update the tests"
```

`--yolo` selects full host filesystem and network access and runs tool calls without approval prompts. It cannot be combined with `--sandbox`, `--approval` or `--network`; it also cannot be used with `buddy resume`, which keeps the resumed session's existing policy. Project MCP configuration still requires its normal project trust approval.

| Flag | Default | Behavior |
|---|---|---|
| `--sandbox` | `full-access` | `read-only` allows native reads, listings and search. `workspace-write` adds native file writes and edits. `full-access` permits host tools when the other settings allow them. |
| `--approval` | `always` | `always` uses the existing approval flow. `on-request` automatically allows native reads, listings and searches. `never` allows only those read operations and never prompts. `yolo` is reserved for `--yolo`. |
| `--network` | `enabled` | `disabled` removes tools capable of arbitrary network access. The model provider still receives requests and can receive file contents. |

Delegated work requires approval and inherits the parent tool restrictions. Native file tools use workspace-rooted paths. Writes replace regular files and can change inode identity. Buddy continues writing its own history and runtime state.

#### Restricted Bash on Linux

On Linux amd64 and arm64, restricted Bash requires `/usr/bin/bwrap`, user namespaces, seccomp, mount metadata and a compatible system layout. Restricted sessions omit Bash when the launcher is missing or unsupported. If sandbox setup fails, the command fails without retrying on the host. The `never` approval mode always omits Bash.

- `read-only` mounts the project at `/workspace` without write access. `workspace-write` makes changes there visible to the host. Both allow approved shell calls. With `full-access --network disabled`, Bash uses the writable workspace sandbox too.
- Each command starts with a private temporary directory and home, a fixed search path, and selected read-only system tools and libraries. Host credentials, user caches and custom toolchains may be unavailable. Files already inside the workspace, including secrets and repository metadata, remain accessible.
- Disabled networking uses a separate network namespace and denies new sockets. Enabled networking permits IPv4 and IPv6 connections, including host services. Model-provider traffic is independent.
- Before each launch Buddy checks the workspace for nested mounts, hard-linked regular files and special files. These cause rejection. The check assumes other host processes do not introduce new mounts or links during execution.
- Restricted modes exclude MCP servers and dedicated memory and skill writers. Host-side integrations, resource limits and other processes are outside this shell boundary.

Use the same settings with `--continue` and when reopening a saved conversation. Buddy rejects a mismatch. One-shot `buddy resume` uses the flags supplied at resume time. An existing daemon must advertise policy support. Restart older daemons after their active work is safe to stop.

### Interactive policy and approvals

The conversation footer shows the effective tool scope, approval mode and configured tool network setting when space permits. Use `/status` to see the workspace, model, runtime, Ctrl+C behavior, configured sandbox, tool restrictions and Bash and MCP availability. This local command does not send a model request. A detected Bubblewrap launcher still has to pass sandbox setup on each call.

Review the command or arguments before choosing `1` to allow once or `3` to deny. When offered, `2` allows the exact Bash command or the selected native read tool across paths for this session. Use `4` to inspect or edit the JSON, especially when the preview ends in an ellipsis. Enter approves the edited arguments once, Shift+Enter inserts a newline and Esc returns to the card. Below 20 columns or 12 rows, resize before allowing a request. Denial remains available outside the editor.

### Tool approval

With the default policy, one-shot tasks, standalone execution, local fallback and attached one-shot sessions ask before each registered tool call, including reads and child-agent calls. Review the tool and arguments. Type `y` or `yes` and press Enter to allow one call. The default is denial.

Both input and output must be terminals for this prompt. Piped prompts, redirected output and line-mode conversations cannot grant tool approval. A model can continue after a denial, so completion alone does not establish that a requested command ran.

A one-shot daemon request expires after 15 minutes. Detaching or transferring control denies an outstanding request. New calls without a controller are denied. Interactive conversations retain their existing reconnect window and session approval options.

This policy governs tool calls. MCP server startup follows [project approval](mcp.md#project-approval). With the default full-access and enabled network settings, approved commands run with the host user's filesystem and network access.

---

## Global Flags

| Flag | Type | Default | Description |
| :--- | :--- | :--- | :--- |
| `--config` | string | `""` | Path to custom configuration file (`buddy.yaml`). |
| `--workspace` | string | `"."` | Target workspace directory path. |
| `--socket` | string | `""` | Path to custom Unix domain socket (default: `~/.buddy/daemon.sock`). |
| `--standalone` | bool | `false` | Run in-process without daemon connection or spawning. |
| `--continue` | bool | `false` | Resume the latest conversation in the active workspace. |
| `-v`, `--verbose` | bool | `false` | Enable verbose debug logging to stderr. |

---

## Subcommands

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

## Tool environment

Unrestricted Bash and stdio MCP servers inherit only these environment variables when present
in the caller's environment.

- Command lookup and user directories use `PATH`, `HOME`, `USER`, `LOGNAME`, `USERPROFILE`, `USERNAME`, `SYSTEMROOT`, `WINDIR` and `PATHEXT`.
- Locale and terminal settings include `LANG`, `LC_ALL`, `LC_CTYPE`, `TERM` and `TZ`.
- Temporary directories use `TMPDIR`, `TMP` and `TEMP`.

Commands relying on exported API keys, proxy settings or custom variables may
need adjustment. Explicit MCP server environment settings still apply after
filtering. MCP configuration can expand variables from Buddy's environment.
Review project MCP files before [approving them](mcp.md#project-approval) with `buddy mcp trust`. This filter
does not restrict filesystem access, network access or access to credentials
stored in files.
