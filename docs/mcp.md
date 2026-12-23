# Model Context Protocol (MCP) Integration

Buddy Agent implements first-party client support for the Model Context Protocol (MCP) using the official `modelcontextprotocol/go-sdk`. This allows Buddy to discover and execute tools from external servers over stdio and remote Server-Sent Events (SSE).

## Architecture

```
┌─────────────────────────────────────────────────────────────┐
│                       BUDDY AGENT                           │
│                                                             │
│   Tool Registry ──► MCP ClientManager                       │
│                           │                                 │
│        ┌──────────────────┴──────────────────┐              │
│        ▼                                     ▼              │
│   Stdio Transport                       SSE Transport       │
└────────┬─────────────────────────────────────┬──────────────┘
         │ Subprocess (Setpgid)                │ HTTP Stream
         ▼                                     ▼
  Local Stdio Server                    Remote SSE Server
  (Node / Python / Go)                  (External Service)
```

## Transport Types

### 1. Stdio Transport (Local Processes)
* **Process Group Isolation**: Stdio server processes are spawned inside dedicated operating system process groups (`Setpgid: true` on POSIX, Job Objects on Windows).
* **Supervised Staged Termination**: When the session or daemon shuts down, the MCP transport issues `SIGTERM`, grants a 1.5-second grace window, and escalates to `SIGKILL` sent to the negative process group ID (`-PGID`).
* **Environment Inheritance**: Buddy applies the [tool environment allowlist](cli.md#tool-environment) before adding explicit server overrides. Bare commands (`npx`, `python`, `node`) are resolved against the merged `PATH` before execution.
* **Working Directory Normalization**: Relative working directories in server configurations are normalized against the project workspace.

### 2. SSE Transport (Remote Services)
* Connects to external HTTP/HTTPS endpoints serving Server-Sent Events.
* Supports custom headers for authorization (e.g. `Authorization: Bearer <token>`).

---

## Project approval

Buddy skips project MCP entries by default. Global servers remain active, even when an unapproved project defines a server with the same name.

1. In the workspace directory, run `buddy mcp list`. It shows commands and URLs without expanding variables. Literal secrets may still be visible.
2. Inspect the complete `.buddy/mcp.json`, including arguments, working directories, environment variables, headers and endpoints. Check referenced scripts. Approval allows subprocesses and network connections and can expose environment values.
3. Run `buddy mcp trust` after review. Start a new session to use the approved configuration.
4. Run `buddy mcp untrust` to revoke approval for future starts. Stop existing sessions separately.

Buddy records approval under `~/.buddy/mcp-trust/` for the resolved workspace path and exact file contents. Changes require review again. Restoring approved bytes restores approval unless revoked or replaced. Approval does not pin referenced scripts, executables or environment values. Global servers can run programs in the workspace. Review them separately.

On Linux and macOS, Buddy checks ownership and rejects symlinked approval directories. Keep `~/.buddy` free of group and other write permissions. The `mcp-trust` directory and its records are private (typically `0700` and `0600`). Buddy ignores unsafe approval records, including hard links, and leaves existing directory permissions unchanged. Processes running as your user can still change these files.

## Configuration

MCP servers are configured via JSON files located at `~/.buddy/mcp.json` (global) or `<workspace>/.buddy/mcp.json` (project-specific). Configurations declare servers under the `mcpServers` object key:

```json
{
  "mcpServers": {
    "github": {
      "command": "npx",
      "args": ["-y", "@modelcontextprotocol/server-github"],
      "env": {
        "GITHUB_PERSONAL_ACCESS_TOKEN": "ghp_..."
      }
    },
    "postgres": {
      "command": "docker",
      "args": ["run", "-i", "--rm", "mcp/postgres", "postgresql://localhost/mydb"],
      "workDir": "."
    },
    "remote_service": {
      "url": "https://mcp.internal.example.com/sse",
      "headers": {
        "Authorization": "Bearer token..."
      }
    }
  }
}
```

---

## Tool Discovery & Execution

* On startup, Buddy initializes the configured MCP servers, exchanges protocol handshakes, and queries available tools.
* Tools are registered in Buddy's unified tool registry under their declared names. If server namespace collisions occur, tools are qualified with their server name (e.g. `github_create_issue`).
* Tool inputs are validated against the server's declared JSON Schema before execution.
