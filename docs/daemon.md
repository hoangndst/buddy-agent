# Daemon & Wire Protocol

The `buddy-agent` background daemon manages long-running sessions, multi-turn conversation workers, tool authorizations, and client event multiplexing over a Unix domain socket.

## Daemon Lifecycle & Spawning

### Socket Management & Locking
On Linux, Buddy uses `$XDG_RUNTIME_DIR/buddy/buddy.sock` when that variable is set. Otherwise it uses `~/.buddy/buddy.sock`. Override the path with `--socket` or `BUDDY_SOCKET_PATH`.

On Linux and macOS, choose a socket directory owned by your account with no group or other write access. Buddy creates missing directories with mode `0700`. The immediate parent must be a real directory. The companion `.lock` file must be a private regular file with one link. Buddy keeps the lock file after shutdown so subsequent instances lock the same inode. It replaces an existing socket only when the account owns it and the connection is refused. A regular file or symbolic link at that path blocks startup.

The daemon sets the socket to `0600`. Both ends check the peer's effective user ID through the kernel before exchanging RPC messages. The client can start a daemon automatically if none is listening.

### Local trust boundary

Treat every process running under your account as a trusted RPC client. It can supply credentials, workspace paths and explicit MCP definitions. Buddy checks the user ID and cannot establish which application sent those settings. Use separate accounts for mutually untrusted processes.

The CLI loads repository MCP definitions only after [project approval](mcp.md#project-approval). The daemon rechecks the approved workspace and file snapshot before discovery. An explicit RPC configuration without a project snapshot is a trusted client input. Restricted policies exclude external MCP servers.


---

## Wire Protocol (JSON-RPC 2.0)

Communication over the socket uses line-delimited JSON-RPC 2.0 (NDJSON). Each frame is a single UTF-8 JSON object terminated by `\n`. The maximum frame size is 1 MiB (`protocol.DefaultMaxMessageSize`).

### RPC Methods

| Method | Role | Description |
| :--- | :--- | :--- |
| `conversation.start` | Client $\rightarrow$ Daemon | Start a new multi-turn conversation with an initial prompt. |
| `conversation.submit` | Client $\rightarrow$ Daemon | Submit a follow-up prompt or steering input to an active conversation. |
| `conversation.resume` | Client $\rightarrow$ Daemon | Resume a previous conversation by ID or select the latest workspace conversation. |
| `conversation.sync` | Client $\rightarrow$ Daemon | Subscribe to conversation events with monotonic epoch/sequence cursors. |
| `conversation.list` | Client $\rightarrow$ Daemon | List eligible conversations for a workspace. |
| `turn.interrupt` | Client $\rightarrow$ Daemon | Abort the actively executing turn or tool in a conversation. |
| `permission.respond` | Client $\rightarrow$ Daemon | Deliver user authorization decision (`allow_once`, `allow_session`, `deny`). |
| `session.cancel` | Client $\rightarrow$ Daemon | Cancel an active task execution. |
| `daemon.stop` | Client $\rightarrow$ Daemon | Programmatically request daemon graceful shutdown. |

### Conversation Recovery

`conversation.sync` returns committed transcript pages in stable order. A page token is opaque and bound to the conversation and captured history revision; send that revision with each subsequent page request. A malformed or mismatched token returns JSON-RPC `-32602`, so clients can restart from the first page. Transcript membership, content, and ordering are pinned for the page sequence, while lifecycle fields such as submission status can reflect newer state.

Clients that only need to wait on a known request can pass `target_submission_id` or `target_turn_id` to receive its current lifecycle state without loading every turn state. `omit_turns: true` omits the legacy all-turns response; older clients that leave it unset retain that response. Target status contains IDs and state only, never prompt text. Unknown targets are returned as absent.

`output_incomplete` means live event history may be unavailable for the requested event cursor. It does not mean the durable turn failed: clients should use the targeted turn status and committed transcript to distinguish completion, failure, or interruption from an event gap.

### Streaming Notifications

| Notification | Role | Description |
| :--- | :--- | :--- |
| `session.event` | Daemon $\rightarrow$ Client | Live stream event notification (`text_delta`, `tool_call`, `tool_result`, `text_complete`). |
| `session.permission_request` | Daemon $\rightarrow$ Client | Request human-in-the-loop authorization for a tool call. |
| `conversation.evicted` | Daemon $\rightarrow$ Client | Notification that an idle conversation worker was evicted from memory. |

---

## Session Workers & Detachment

### Primary Controller vs. Observers
* **Primary Controller**: The client connection that initiated or explicitly attached to a conversation with `take_control=true`. Has permission to submit input, approve tool calls, or cancel execution.
* **Observers**: Additional attached clients receiving read-only event broadcasts.

### Detached Ergonomics & Zero Deadlocks
* When a client disconnects (`Ctrl+D`, closed terminal, or SSH drop), the worker continues running in the background.
* Live events are buffered in a monotonic in-memory ring buffer (up to 2,048 events) for subsequent reattachment.
* A pending approval expires after 15 minutes from creation. The first controller disconnect shortens the deadline to five minutes from that disconnect; reconnects and later disconnects do not extend it. Reattaching immediately replays the pending request.
* `allow_session` caches read-only tool names or the exact raw bash command string in the current conversation worker. Modified arguments are allowed once and are recorded as executed.
