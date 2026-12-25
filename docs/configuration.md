# Configuration Reference

Buddy Agent loads configuration from environment variables (including `.env` files), declarative JSON/Markdown files under `~/.buddy/` and `<workspace>/.buddy/`, and CLI flags with deterministic precedence:
1. **CLI Flags** (highest priority)
2. **Environment Variables** (or `.env` in the current working directory)
3. **Built-in Defaults** (lowest priority)

## Environment Variables

Buddy Agent automatically loads a `.env` file in the working directory on startup if present.

| Variable | Default | Description |
| :--- | :--- | :--- |
| `BUDDY_API_TYPE` | `auto` | Provider wire protocol: `auto`, `openai`, `chat`, `responses`, `anthropic`, or `gemini`. `auto` detects Anthropic/Gemini from `BUDDY_BASE_URL` or defaults to OpenAI auto-detection. |
| `BUDDY_API_KEY` | provider-specific | Overrides the API key for any provider. Falls back to `ANTHROPIC_API_KEY` (when `BUDDY_API_TYPE=anthropic`), `GEMINI_API_KEY` / `GOOGLE_API_KEY` (when `BUDDY_API_TYPE=gemini`), or `OPENAI_API_KEY` otherwise. |
| `OPENAI_API_KEY` | `""` | API key for OpenAI and OpenAI-compatible endpoints. |
| `ANTHROPIC_API_KEY` | `""` | API key for native Anthropic Messages API (`BUDDY_API_TYPE=anthropic`). |
| `GEMINI_API_KEY` / `GOOGLE_API_KEY` | `""` | API key for native Gemini GenerateContent API (`BUDDY_API_TYPE=gemini`). |
| `BUDDY_BASE_URL` / `OPENAI_BASE_URL` | protocol default | Endpoint base URL. Defaults: `http://localhost:11434/v1` (OpenAI/auto), `https://api.anthropic.com` (Anthropic), `https://generativelanguage.googleapis.com` (Gemini). |
| `BUDDY_MODEL` | `qwen2.5-coder:7b` | Default model identifier. |
| `BUDDY_REASONING_EFFORT` | `""` | Reasoning effort for reasoning models (`none`, `low`, `medium`, `high`). |
| `BUDDY_SOCKET_PATH` | [Platform default](daemon.md#socket-management--locking) | Unix domain socket path for daemon IPC. |
| `BUDDY_DB_PATH` | `~/.buddy/history.db` | Path to the SQLite trajectory database. |
| `BUDDY_WORKSPACE` | `.` | Target workspace directory. |
| `BUDDY_HISTORY_FILE` | `~/.buddy/history.jsonl` | Path to persisted TUI prompt history (latest 500 entries). |
| `BUDDY_MAX_STEPS` | `0` | Unset, blank, or `0` allows unlimited main-agent steps. A positive integer caps each turn. Invalid or negative values fall back to `30`. |
| `BUDDY_MAX_CONTEXT_TOKENS` | `64000` (cloud) / `16384` (local) | Context token limit before compaction triggers. |
| `BUDDY_MAX_OUTPUT_CHARS` | `10000` | Tool output truncation limit. |
| `BUDDY_WORKING_TAIL_SIZE` | `5` | Active turn blocks retained before compaction. |
| `BUDDY_DEBUG` | `false` | Enable verbose debug logging. |

Uncapped turns can keep consuming tokens until completion or interruption. Press `Esc` in chat to interrupt. Buddy stops short cycles of identical tool calls and results after four repetitions. Delegated agents retain separate step limits.

### Example `.env` File

```bash
# Provider Selection (auto, openai, chat, responses, anthropic, gemini)
BUDDY_API_TYPE=auto
OPENAI_API_KEY=sk-...
BUDDY_MODEL=gpt-4o
BUDDY_BASE_URL=https://api.openai.com/v1

# Execution Constraints
BUDDY_MAX_STEPS=0
BUDDY_MAX_CONTEXT_TOKENS=64000
BUDDY_MAX_OUTPUT_CHARS=10000
```

---

## Model Providers

### OpenAI
```bash
export BUDDY_API_TYPE="openai" # or "chat" / "responses" / "auto"
export OPENAI_API_KEY="sk-..."
export BUDDY_MODEL="gpt-4o"
buddy
```

### Anthropic
```bash
export BUDDY_API_TYPE="anthropic"
export ANTHROPIC_API_KEY="sk-ant-..."
export BUDDY_MODEL="claude-sonnet-4-5"
buddy
```

### Gemini
```bash
export BUDDY_API_TYPE="gemini"
export GEMINI_API_KEY="AIza..."
export BUDDY_MODEL="gemini-2.5-pro"
buddy
```

### Ollama (Local)
```bash
export BUDDY_BASE_URL="http://localhost:11434/v1"
export BUDDY_MODEL="qwen2.5-coder:14b"
export BUDDY_API_KEY="ollama"
buddy
```

### OpenRouter
```bash
export BUDDY_BASE_URL="https://openrouter.ai/api/v1"
export BUDDY_API_KEY="sk-or-..."
export BUDDY_MODEL="meta-llama/llama-3.3-70b-instruct"
buddy
```

---

## Configuration Files

### User Preferences (`~/.buddy/preferences.json`)
Persists user-level TUI settings written atomically with `0600` permissions (for example when switching themes via `/theme <name>`). `NO_COLOR` always overrides saved color themes with `mono`.

```json
{
  "theme": "tokyo-night"
}
```

### Permission Rules (`.buddy/permissions.local.json`)
Declarative allow, ask, and deny rules are loaded from `~/.buddy/permissions.json` (global) and `<workspace>/.buddy/permissions.local.json` (project-local, up to 1 MiB). Evaluation precedence is strictly: `deny` → `ask` → `allow` → default (`ask`).

Rules use `Tool(specifier)` syntax or a bare tool name:

```json
{
  "allow": [
    "Glob",
    "Bash(go test *)",
    "WebFetch(domain:pkg.go.dev)"
  ],
  "ask": [
    "Bash(git push *)"
  ],
  "deny": [
    "Read(.env)",
    "Read(secrets/**)"
  ]
}
```

### Lifecycle Hooks (`.buddy/hooks.json`)
Deterministic shell hooks are loaded from `~/.buddy/hooks.json` (global) and `<workspace>/.buddy/hooks.json` (project). Project hooks require explicit trust approval before executing.

Supported events: `SessionStart`, `UserPromptSubmit`, `PreToolUse`, `PostToolUse`, `SubagentStop`. Each matching command receives a JSON payload on stdin and is capped at 60 seconds timeout (default 10s) and 64 KiB output.

```json
{
  "hooks": {
    "PostToolUse": [
      {
        "matcher": "edit_file|write_file",
        "hooks": [
          {
            "type": "command",
            "command": "gofmt -w .",
            "timeout": 15
          }
        ]
      }
    ]
  }
}
```

### Custom Slash Commands (`.buddy/commands/*.md`)
Reusable slash commands are loaded from `~/.buddy/commands/*.md` (global) and `<workspace>/.buddy/commands/*.md` (project, overriding global commands with the same name). Reads in the project workspace are confined via `os.OpenRoot(workspace)` and skip files larger than 32 KiB. `$ARGUMENTS` is replaced with command arguments (or appended if omitted).

```markdown
---
name: review
description: Review current git diff for bugs and regressions
model: gpt-4o
---
Inspect `git diff` and report any bugs, security issues, or missing tests.
$ARGUMENTS
```

### Custom Subagents (`.buddy/agents/*.md`)
Custom subagent personas are loaded from `~/.buddy/agents/*.md` (global) and `<workspace>/.buddy/agents/*.md` (project, overriding global agents with the same name). Reads in the project workspace are confined via `os.OpenRoot(workspace)` and skip files larger than 32 KiB.

Supported frontmatter fields: `name`, `description`, `model`, `reasoning_effort`, `read_only`, `tools`, `disallowed_tools`.

```markdown
---
name: auditor
description: Read-only security reviewer
read_only: true
reasoning_effort: high
tools:
  - read_file
  - search_files
  - glob
---
Audit the specified code paths for injection, traversal, and auth bugs.
```

### Worktree Includes (`.worktreeinclude`)
When launching an isolated session with `buddy -w <name>` (or `--worktree`), Buddy checks `<repoRoot>/.worktreeinclude` for newline-separated relative file paths or globs (ignoring blank lines and `#` comments). Matching regular files are copied from the repository root into `.buddy/worktrees/<name>` using root-confined reads/writes, skipping symlinks, path escapes, and `.git/`.

```gitignore
.env
.env.local
config/local.json
```

### Model Context Protocol (MCP) Configuration
MCP servers are configured via JSON documents loaded from:
* Global configuration: `~/.buddy/mcp.json`
* Project configuration: `<workspace>/.buddy/mcp.json`

After [explicit project approval](mcp.md#project-approval), project configuration merges on top of global configuration by server name, allowing individual projects to add servers or disable global servers via `"disabled": true`.

See [MCP Integration](mcp.md) for complete schema documentation and server configuration examples.
