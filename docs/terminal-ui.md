# Terminal User Interface (TUI)

Buddy Agent includes an interactive, full-screen terminal interface built with Bubble Tea and Lip Gloss v2. It manages multi-turn conversations, live text streaming, prompt composition, collapsed exploration tool groups, collapsible reasoning blocks, inline diff previews, multimodal image attachments, checkpoint rewinding, conversation forking, and tool approvals. Completed assistant responses render Markdown, tables, ASCII diagrams, and fenced code in the terminal. The interface uses a theme-as-data skin engine with Buddy's warm orange palette as default, plus built-in themes (`buddy`, `tokyo-night`, `catppuccin`, `gruvbox`, `mono`) adjusted for light and dark terminals via OSC 11 background detection and `COLORFGBG`.

## Welcome Screen

Before the first prompt, Buddy shows a framed welcome panel with its corgi mascot, model, workspace, build version, runtime status, starter guidance, and useful commands. The mascot is rendered from the checked-in Buddy SVG as Unicode half-block pixel art, so it works in SSH, tmux, Warp, and standard terminals without image protocols. Wide terminals use the larger artwork; compact terminals use a smaller variant, and narrow terminals omit the mascot to preserve room for the composer. `NO_COLOR` and monochrome terminals use shaded Unicode blocks instead of ANSI colors. The mascot appears only while the conversation has no transcript content.

## User Interface Layout

At standard terminal sizes (80×24 or larger), Buddy uses a compact identity header, a scrollable conversation, a one-line composer that grows with multiline input, and a status footer:

```
Buddy
gpt-5.4 · /path/to/project · main

› Please inspect the failing test.

◆ The failure comes from the updated renderer.

▸ Thinking…

✓ 1 tool call · shell · 4.2s  + Show details

› What should we figure out?
● gpt-5.4 · ~/project · ask · 42% ctx · high · 42 t/s · $0.0124
```

The footer status line displays:
* **Status dot** — green when ready, amber when running/restoring/awaiting approval, red on error.
* **Model** — active model name.
* **Workspace** — current workspace path (shortened to basename if needed to fit).
* **Approval policy** — `ask`, `on-request`, `read-only`, or `yolo`.
* **Plan mode badge** — `plan` when toggled on via `/plan`.
* **Context usage meter** — `<pct>% ctx` when a token limit is configured (neutral below 75%, amber at 75%+, red at 90%+).
* **Reasoning effort** — active level (`low`, `medium`, `high`, etc.) when set.
* **Live telemetry** — streaming output rate (`t/s`) and cumulative estimated session cost (`$0.xxxx`) when non-zero.

At compact sizes (40–79 columns or 12–23 rows), Buddy shortens the header and trims secondary hints. Below 40 columns or 12 rows, it hides optional metadata before the active interaction.

The transcript scrolls independently from the composer; use the mouse wheel or `PageUp`/`PageDown` to inspect history. Read-only exploration tool calls (`list_directory`, `read_file`, `search_files`, `glob`, `lsp_diagnostics`, `lsp_definition`, `lsp_references`, `lsp_hover`, `repo_map`, `recall_sessions`, `load_skill`, `web_fetch`, `web_search`) collapse by default when they succeed and render compact summaries (such as `Explored files`), while failed tool calls expand automatically. Long outputs (> 500 chars or paged output refs) also collapse by default. Model reasoning events appear as collapsible `▸ Thinking…` / `▾ Thinking…` blocks toggled with `Ctrl+T` or via transcript focus.

Workspace and conversation pickers, `/diff`, `/rewind`, and output inspection use the same header and contextual controls. They temporarily replace the conversation and composer while keeping the prompt draft in memory.

## Core Interaction Patterns

### 1. Multiline Composer, Prompt History & Inline Shell-Out (`!cmd`)
* **Multiline Editing**: Press `Shift+Enter`, `Alt+Enter`, or `Ctrl+J` to insert a newline. Press `Enter` to submit the prompt.
* **Prompt History**: Use `Up` at the first line and `Down` at the last line to browse submitted prompts. `Ctrl+P` and `Ctrl+N` browse history from any line. Returning past the newest entry restores the unsent draft. The latest 500 prompts persist in `~/.buddy/history.jsonl`; `BUDDY_HISTORY_FILE` overrides the path.
* **Inline Shell-Out (`!<command>`)**: Submitting input starting with `!` (for example `!git status`) executes the command directly in the workspace with a filtered environment, a 30-second timeout, and a 16 KiB output cap. The command and its output render inline as a tool block and are injected into conversation context without calling the model immediately.

### 2. Multimodal `@image.png` Attachments & Fuzzy `@` File Picker
Typing `@` opens a cached recursive fuzzy file picker (up to 2,000 files, skipping `.git`, `node_modules`, `vendor`, `bin`, build caches, and `.gitignore` matches) so queries like `@tui/comp` quickly rank `internal/tui/composer.go`. Use `Up`/`Down` to select, `Tab` to complete, `Enter` to insert, and `Esc` to close.

When you submit a prompt containing `@<path>` tokens ending in `.png`, `.jpg`, `.jpeg`, `.webp`, or `.gif`, Buddy loads each workspace-relative image (validated by magic bytes, capped at 10 MiB), attaches it to the provider request, and shows an `Attached image: <path>` notice.

### 3. Slash Commands
Built-in slash commands:
* `/status`: Show workspace, model, runtime, approvals, and tool access policy.
* `/help`: Open the 2-column keybinding and slash-command help modal (also bound to `?` on an empty composer).
* `/clear`: Clear the visible transcript viewport.
* `/quit` (or `/exit`): Detach from the session and leave background daemon tasks running.
* `/resume` or `/sessions`: Open the workspace and conversation switcher picker (also bound to `Ctrl+G`).
* `/steer <instruction>`: Inject guidance into the actively running agent turn at the next model-request boundary.
* `/queue <prompt>`: Queue a follow-up prompt behind the active turn.
* `/interrupt`: Cancel the currently executing turn immediately.
* `/copy`: Request an OSC 52 clipboard copy of the transcript text currently loaded in the client.
* `/copy-last`: Copy the latest completed assistant response.
* `/diff`: Review changed files in the active conversation workspace, with labels for pre-existing changes and Buddy file-tool edits.
* `/theme [name]`: Open the interactive theme picker with live preview (or switch directly by name) and persist the choice to `~/.buddy/preferences.json`.
* `/context`: Show model, theme, plan mode, estimated context usage, and transcript block counts.
* `/usage`: Show session token usage, reasoning tokens, prompt-cache hit rate, and estimated USD cost.
* `/cost`: Alias for `/usage` displaying estimated session cost and token telemetry.
* `/compact [instructions]`: Request context compaction, optionally with focus instructions.
* `/model [name]`: Open the interactive model picker or switch directly by name.
* `/effort [none|low|medium|high]`: Show or update live reasoning effort for the active conversation.
* `/plan`: Toggle read-only `plan` mode in the footer status line.
* `/vim`: Toggle Vim keybindings (normal/insert modes) in the composer.
* `/ps`: Open the background shell jobs picker (`k`/`x`/`Enter` kills a job).
* `/new`: Start a fresh conversation.
* `/archive`: Archive the current conversation.
* `/delete`: Delete the current conversation.
* `/export [file.md]`: Export the conversation transcript as Markdown to a workspace-relative file (default `buddy-transcript-<YYYYMMDD-HHMMSS>.md`) using root-confined atomic writes.
* `/rewind [code|chat|both]`: Open the 2-step shadow-git checkpoint picker (showing diff stats, then selecting `Code + Chat`, `Code only`, or `Chat only`), or pass a mode directly. Also accessible via double-`Esc` when the composer is empty.
* `/fork`: Atomically fork the current conversation into a new branch without mutating the source conversation.
* `/doctor`: Run environment and workspace diagnostics inline.
* `/memory`: Show `SOUL.md`/`USER.md`/`MEMORY.md` presence, loaded `AGENTS.md`/`CLAUDE.md` hierarchy, and progressive skills index.
* `/init`: Inspect the workspace and write or update a concise, accurate `AGENTS.md`.
* `/review [base]`: Review uncommitted changes (or `git diff <base>...HEAD` when `<base>` is supplied) for bugs, security/race issues, and missing tests.
* `/mcp`: Open the interactive MCP server picker (`r`/`Enter` reloads config and registers MCP prompts as `/mcp:<server>:<prompt>`).
* `/permissions`: Open the interactive permission rules picker (`d`/`x`/`Backspace` removes local rules).
* `/hooks`: Open the interactive lifecycle hooks picker (`t`/`Enter` toggles project trust).
* `/rename <title>`: Set the display title for the active conversation.
* `/recap`: Show a summary of turns, tools, git branch, estimated tokens, and cost.
* `/btw <question>`: Submit a brief side question without altering the current plan.
* `/loop <interval> <prompt>` / `/loop stop`: Periodically submit a prompt while idle (minimum interval `5s`).
* `/skills`: List loaded workspace and global skills.
* `/worktree`: List git worktrees for the current repository.

Custom slash commands can also be added as Markdown files under `~/.buddy/commands/*.md` or `<workspace>/.buddy/commands/*.md`. They automatically register in the `/` autocomplete menu with their frontmatter `description`. For CLI environment diagnostics, run `buddy doctor`.

### 4. Interactive Tool Approvals & Inline Diffs
When a tool call requires confirmation, the TUI shows its arguments in an approval card while conversation events continue streaming. For `edit_file`, `write_file`, and `apply_patch`, Buddy synthesizes a compact color-coded unified diff preview (`+` green, `-` red, `@@` cyan, respecting `NO_COLOR`/`TERM=dumb`) directly inside the modal.

Press `1` to allow once, `2` to allow matching read-only tools or the exact same bash command for this conversation, `3` to deny, or `4` to edit the JSON arguments and allow once. In the editor, `Enter` submits and `Shift+Enter`/`Alt+Enter`/`Ctrl+J` inserts a newline. `Esc` returns to the approval choices or denies when viewing the choice list.

### 5. Mouse Selection
* **Drag-select**: Highlight and copy text directly from the transcript via OSC 52 on release.
* **Double-click**: Select and copy the word under the cursor.
* **Triple-click**: Select and copy the full line under the cursor.
* **Overlay selection**: Drag-select and copy also works inside `/diff` and output inspector overlays.

### 6. Keyboard Shortcuts

| Shortcut | Context | Action |
| :--- | :--- | :--- |
| `Enter` | Idle / Working | Submit prompt (runs immediately when idle; queues when busy). |
| `Shift+Enter` / `Alt+Enter` / `Ctrl+J` | Composer / Approval editor | Insert a newline. |
| `Up` / `Down` | Composer | Navigate prompt history at the first or last line; otherwise move within the draft. |
| `Ctrl+P` / `Ctrl+N` | Composer | Navigate prompt history from any line. |
| `Ctrl+E` / `Alt+Q` | TUI (pending prompts) | Open the queued/steering prompt editor picker (`Alt+Q` always; `Ctrl+E` when composer is empty). |
| `Shift+Tab` | Composer | Cycle mode (`normal` → `accept-edits` → `plan`). |
| `Tab` | Composer (while running) | Queue current draft behind the active turn. |
| `Ctrl+R` | Composer | Interactive reverse history search. |
| `Ctrl+V` | Composer | Paste an image from the system clipboard as an attachment chip. |
| `Ctrl+X` `Ctrl+E` | Composer | Open draft in `$VISUAL`/`$EDITOR`. |
| `Ctrl+U` / `Ctrl+K` / `Ctrl+W` / `Ctrl+Y` | Composer | Kill text to kill-ring and yank back. |
| `Ctrl+F` / `n` / `N` | Transcript | Search transcript blocks and jump between matches. |
| `Alt+Up` / `Alt+Down` | Transcript | Jump between user turns. |
| `?` | Empty composer | Open the 2-column help modal. |
| `s` | `/diff` | Toggle side-by-side diff view (auto-enabled at width ≥ 120). |
| `Ctrl+G` | TUI | Open the workspace and conversation switcher picker (`/sessions`). |
| `Ctrl+B` | TUI (width ≥ 120) | Toggle the collapsible right-hand workbench side panel (tasks, diff stats, subagents, BG jobs). |
| `Ctrl+T` | TUI | Expand or collapse all `▸ Thinking…` reasoning blocks. |
| `Ctrl+O` | TUI | Expand or collapse all tool activity groups. |
| `c` | Side Chat / Transcript focus (`F6`) | Copy the latest Side Chat answer or focused transcript block to clipboard. |
| `Esc` (single) | Working / Overlay | Interrupt active turn; close picker/completion list; return from approval editor or deny. |
| `Esc` `Esc` (double, within 600ms) | Idle, empty composer | Open the `/rewind` checkpoint picker (`code` + `chat`). |
| `Ctrl+C` | Any | Detach from the daemon-backed conversation; stop standalone execution. |
| `F6` | TUI | Switch keyboard focus between the composer and transcript activity. |
| `Up` / `Down` | Transcript focus | Select an activity or reasoning block; inside an output pager, scroll the current page. |
| `Enter` | Transcript focus | Open a selected output pager or expand/collapse activity or reasoning details. |
| `PageUp` / `PageDown` | Transcript focus | Scroll transcript history; inside an output pager, move between output pages. |
| `Up` / `Down` | `/diff` | Select a changed file; scroll within the open diff. |
| `Enter` | `/diff` | Open the selected file diff. |
| `PageUp` / `PageDown` | `/diff` file view | Move between diff hunks. |
| `Left` / `Right` | Output pager / `/diff` file view | Scroll long lines horizontally. |
| `Esc` | Pager / `/diff` | Return to the activity or file list, then close the view. |

Use `/interrupt` to stop the active turn. Use `/quit`, `/exit`, or `Ctrl+C` to leave the client; daemon execution continues after the client exits.

Additional interactive commands:
- `/btw <question>` and `/side [question]` — open the Side Chat drawer/split pane for non-transcript side questions and follow-ups (animated shimmer runs independently of the main turn).
- `/config` — open the interactive runtime configuration picker (plan, accept-edits, vim, side panel, model, effort, theme, statusline); toggles refresh in place and Vim/statusline preferences persist to `~/.buddy/preferences.json`.
- `/skills`, `/worktree`, `/agents`, `/statusline` — preview loaded skill instructions, switch active git worktrees, focus/expand subagent activity blocks, and toggle persistent footer telemetry badges.
- `/mcp` — displays live daemon MCP server status and supports reconnect in both daemon and standalone modes.
- Chained custom slash commands (e.g. `/skill-a /skill-b extra context`) expand and concatenate in sequence. Code blocks in assistant messages support one-key copying via `ActionCopyCodeBlock`.
