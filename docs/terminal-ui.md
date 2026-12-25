# Terminal User Interface (TUI)

Buddy Agent includes an interactive, full-screen terminal interface built with Bubble Tea and Lip Gloss v2. It manages multi-turn conversations, live text streaming, prompt composition, grouped tool activity, collapsible reasoning blocks, inline diff previews, and tool approvals. Completed assistant responses render Markdown and fenced code in the terminal. The interface uses a theme-as-data skin engine with Buddy's warm orange palette as default, plus built-in themes adjusted for light and dark terminals via OSC 11 background detection and `COLORFGBG`.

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
● gpt-5.4 · ~/project · ask · 42% ctx
```

The footer status line displays:
* **Status dot** — green when ready, amber when running/restoring/awaiting approval, red on error.
* **Model** — active model name.
* **Workspace** — current workspace path (shortened to basename if needed to fit).
* **Approval policy** — `ask`, `on-request`, `read-only`, or `yolo`.
* **Plan mode badge** — `plan` when toggled on via `/plan`.
* **Context usage meter** — `<pct>% ctx` when a token limit is configured (neutral below 75%, amber at 75%+, red at 90%+).

At compact sizes (40–79 columns or 12–23 rows), Buddy shortens the header and trims secondary hints. Below 40 columns or 12 rows, it hides optional metadata before the active interaction. If the terminal is only one row high, Buddy shows the composer or pending approval keys. Approval remains pending if the terminal is too narrow to show every available decision key; resize before responding.

Workspace and conversation names may be shortened to fit. The transcript keeps its message order and scrolls independently from the composer; use the mouse wheel or PageUp/PageDown to inspect history. Tool calls and results appear in a single expandable activity row; opening a group reveals its calls and available output previews. Model reasoning events appear as subtle collapsible `▸ Thinking…` / `▾ Thinking…` blocks toggled with `Ctrl+T` or via transcript focus. Reopened conversations restore bounded, redacted previews; full output inspection remains available while its worker is running. Empty assistant messages do not create blank role labels. Activity status uses text and symbols as well as color, so state remains understandable without color.

Workspace and conversation pickers, `/diff`, and output inspection use the same header and contextual controls. They temporarily replace the conversation and composer while keeping the prompt draft in memory. Non-TTY execution continues to use the existing line-oriented or standalone path without alternate-screen controls.

## Core Interaction Patterns

### 1. Multiline Composer & Inline Shell-Out
* **Multiline Editing**: Press `Shift+Enter`, `Alt+Enter`, or `Ctrl+J` to insert a newline. Press `Enter` to submit the prompt.
* **Prompt History**: Use `Up` at the first line and `Down` at the last line to browse submitted prompts. `Ctrl+P` and `Ctrl+N` browse history from any line. Returning past the newest entry restores the unsent draft. The latest 500 prompts persist in `~/.buddy/history.jsonl`; `BUDDY_HISTORY_FILE` overrides the path.
* **Inline Shell-Out (`!<command>`)**: Submitting input starting with `!` (for example `!git status`) executes the command directly in the workspace with a filtered environment, a 30-second timeout, and a 16 KiB output cap, rendering the command and output inline as a tool block without sending it to the model.

### 2. Slash Commands & Fuzzy `@` File Picker
Type `/` commands in the composer:
* `/steer <instruction>`: Inject guidance into the actively running agent turn at the next model-request boundary.
* `/queue <prompt>`: Queue a follow-up prompt behind the active turn.
* `/interrupt`: Cancel the currently executing turn immediately.
* `/resume` or `/sessions`: Open the workspace and conversation switcher picker (also bound to `Ctrl+G`).
* `/theme [name]`: List or switch color themes at runtime (`buddy`, `tokyo-night`, `catppuccin`, `gruvbox`, `mono`). Supports inline argument completion.
* `/context`: Show model, theme, plan mode, estimated context usage, and transcript block counts.
* `/compact`: Show a compaction notice / request context compaction.
* `/model [name]`: Show the active model or switch the model used for new conversations.
* `/plan`: Toggle the read-only `plan` mode indicator in the footer status line.
* `/status`: Show workspace, approvals, and tool access policy.
* `/help`: Show available commands.
* `/copy`: Request an OSC 52 clipboard copy of the transcript text currently loaded in the client.
* `/copy-last`: Copy the latest completed assistant response.
* `/diff`: Review changed files in the active conversation workspace, with labels for pre-existing changes and successful Buddy file-tool edits.
* `/clear`: Clear the visible transcript viewport.
* `/quit` or `/exit`: Detach from the session and leave background daemon tasks running.

Typing `/` shows matching commands. Typing `@` opens a cached recursive fuzzy file picker (up to 2,000 files, skipping `.git`, `node_modules`, `vendor`, `bin`, build caches, and `.gitignore` matches) so queries like `@tui/comp` quickly rank `internal/tui/composer.go`. Use `Up` and `Down` to select, `Tab` to complete, `Enter` to run a command without arguments or insert a file path, and `Esc` to close the list.

### 3. Interactive Tool Approvals & Inline Diffs
When a tool call requires confirmation, the TUI shows its arguments in an approval card while conversation events continue streaming. For `edit_file`, `write_file`, and `apply_patch`, Buddy synthesizes a compact color-coded unified diff preview (`+` green, `-` red, `@@` cyan, respecting `NO_COLOR`/`TERM=dumb`) directly inside the modal so you can review edits before approving. Expanded file-edit tool blocks in the transcript render unified diffs with the same highlighting.

Press `1` to allow once, `2` to allow matching read-only tools or the exact same bash command for this conversation, `3` to deny, or `4` to edit the JSON arguments and allow once. In the editor, `Enter` submits and `Shift+Enter`/`Alt+Enter`/`Ctrl+J` inserts a newline. `Esc` returns to the approval choices or denies when viewing the choice list.

### 4. Keyboard Shortcuts

| Shortcut | Context | Action |
| :--- | :--- | :--- |
| `Enter` | Idle / Working | Submit prompt (runs immediately when idle; queues when busy). |
| `Shift+Enter` / `Alt+Enter` / `Ctrl+J` | Composer / Approval editor | Insert a newline. |
| `Up` / `Down` | Composer | Navigate prompt history at the first or last line; otherwise move within the draft. |
| `Ctrl+P` / `Ctrl+N` | Composer | Navigate prompt history. |
| `Ctrl+E` | TUI (pending prompts) | Open the queued/steering prompt editor picker. |
| `Ctrl+G` | TUI | Open the workspace and conversation switcher picker (`/sessions`). |
| `Ctrl+T` | TUI | Expand or collapse all `▸ Thinking…` reasoning blocks. |
| `Ctrl+O` | TUI | Expand or collapse all tool activity groups. |
| `Esc` | Picker / Completion / Approval | Close the workspace, conversation, or completion list; cancel approval editing or deny. |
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
