<h1><img src="internal/tui/assets/buddy-favicon.svg" alt="Buddy corgi" width="40" style="vertical-align: middle;" /> buddy-agent</h1>

Buddy Agent is a pure-Go autonomous software engineering agent harness.

## Overview

Buddy runs as a command-line client backed by a local daemon over a Unix domain socket. The daemon manages conversation turns, tool execution, LSP servers, shadow-git checkpoints, hooks, and SQLite persistence, while the Bubble Tea v2 terminal UI handles streaming output, approvals, diffs, and session control.

## Features

- **Interactive terminal UI (Bubble Tea v2)** for multi-turn conversations, theme presets, inline unified diffs, collapsible reasoning and exploration tool groups, double/triple-click and overlay selection, multimodal `@image.png` attachments, and `!cmd` shell-outs.
- **Local daemon & SQLite WAL persistence** with background execution, live reattachment (`buddy attach`), FTS5 cross-session recall (`recall_sessions`), and conversation branching (`/fork`).
- **OS-level sandboxing & execution policy** using Linux Bubblewrap (`bwrap`) + seccomp and macOS Seatbelt (`sandbox-exec`), paired with `--sandbox`, `--approval`, `--network`, `--yolo`, and declarative `.buddy/permissions.local.json` rules.
- **Native multi-provider support** for OpenAI (Chat Completions & Responses APIs), Anthropic Messages, Gemini GenerateContent, and OpenAI-compatible endpoints (Ollama, vLLM, OpenRouter) with prompt-cache telemetry and live reasoning effort control.
- **Daemon-shared LSP & post-edit diagnostics** providing read-only `lsp_diagnostics`, `lsp_definition`, `lsp_references`, and `lsp_hover` tools plus automatic post-edit error/warning feedback.
- **AST `repo_map` & shadow-git checkpoints** with a zero-CGO structural repository map ranked by Personalized PageRank (`internal/repomap`) and isolated snapshot/restore via `/rewind` (`internal/checkpoint`) that never touches your `.git` index or `HEAD`.
- **Extensibility & lifecycle hooks** via trust-gated `.buddy/hooks.json`, Markdown custom slash commands (`.buddy/commands/*.md`), custom subagent personas (`.buddy/agents/*.md`), and supervised MCP servers.
- **Git worktree isolation** (`-w`/`--worktree`) with `.worktreeinclude` copying for parallel isolated sessions (`internal/worktree`).
- **Headless CI, telemetry & diagnostics** with `-p/--print`, `--output-format text|json|stream-json`, `buddy stats`, and `buddy doctor`.
- **Pure Go builds** (zero CGO) for Linux, macOS, and Windows using `modernc.org/sqlite`.

## Documentation

See the [documentation](docs/README.md) for the CLI, configuration, architecture, terminal UI, daemon, persistence, MCP, and subagent guides.

## Getting Started

### Prerequisites
- Go 1.25.4+
- An OpenAI, Anthropic, Gemini, or OpenAI-compatible API endpoint (including local runners such as Ollama)

### Setup

1. Copy the environment configuration:
   ```bash
   cp .env.example .env
   ```
2. Configure your API key, model name, and (optionally) `BUDDY_API_TYPE` and `BUDDY_BASE_URL` in `.env`.
3. Build the binary:
   ```bash
   go build -o bin/buddy ./cmd/buddy
   ```
4. Run:
   ```bash
   ./bin/buddy
   ```
   This opens the interactive TUI when run in a terminal. Common workflows:
   ```bash
   # Continue the latest conversation in the current workspace
   ./bin/buddy --continue

   # Run an isolated git worktree session
   ./bin/buddy -w feat-refactor

   # Non-interactive one-shot or headless CI run
   ./bin/buddy -p "Run the test suite and summarize failures" --output-format stream-json

   # Multi-turn streaming stdin session with optional auto-commit
   ./bin/buddy --input-format stream-json --output-format stream-json

   # Start the HTTP/REST/SSE server
   ./bin/buddy serve --addr 127.0.0.1:7337

   # Inspect usage/cost stats and environment health
   ./bin/buddy stats --models
   ./bin/buddy doctor
   ```
