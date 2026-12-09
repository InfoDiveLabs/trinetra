# MCP server

Lets an AI assistant read this host's monitoring data through the [Model Context Protocol](https://modelcontextprotocol.io). Read-only: no tool changes anything.

Permissions, each with the reason it is needed:

- `net.listen`: opens the HTTP listener the assistant connects to.
- `metrics.read`: `get_status` and `query_series`.
- `alerts.read`: `list_alerts` and `alert_history`.
- `fleet.read`: `list_nodes`.
- `docker.read`: `list_containers`.

## Protocol

Streamable HTTP, one endpoint, `POST /mcp`, JSON-RPC 2.0. Written against the MCP specification revision 2026-07-28 (current at the time of writing), and it also answers the earlier `initialize` handshake used by revisions 2025-11-25, 2025-06-18 and 2025-03-26, because most clients still speak those.

What it implements, and nothing more:

- `initialize` (older revisions): echoes the client's `protocolVersion` if supported, otherwise answers `2025-11-25`. Capabilities: `tools` only.
- `server/discover` and per-request `_meta` (2026-07-28): requests carrying `MCP-Protocol-Version: 2026-07-28` must also send a matching `Mcp-Method` header (and `Mcp-Name` for `tools/call`) and `_meta` protocol version; a mismatch is `400` with `-32020`. Results carry `"resultType": "complete"`.
- An unsupported `MCP-Protocol-Version` gets `400` and `-32022` listing the supported versions. A missing header is treated as an older revision.
- `ping`, `tools/list`, `tools/call`. An unknown tool is JSON-RPC `-32602`; a failing tool call (bad arguments, host error) is a normal result with `isError: true`.
- Notifications and client responses get `202` with no body.
- Every reply is a single `application/json` object; it never opens an SSE stream. A request whose `Accept` header allows neither `application/json` nor `*/*` gets `406`.
- Stateless: no `Mcp-Session-Id` is issued and one sent by a client is ignored. `GET` and `DELETE` get `405`. Batch arrays are rejected (`-32600`).
- Notification and `initialized` ordering is not enforced.

References: [transports (2025-11-25)](https://modelcontextprotocol.io/specification/2025-11-25/basic/transports), [Streamable HTTP (2026-07-28)](https://modelcontextprotocol.io/specification/2026-07-28/basic/transports/streamable-http), [lifecycle (2025-11-25)](https://modelcontextprotocol.io/specification/2025-11-25/basic/lifecycle), [versioning (2026-07-28)](https://modelcontextprotocol.io/specification/2026-07-28/basic/versioning), [tools](https://modelcontextprotocol.io/specification/2026-07-28/server/tools).

## Security

- The server does not listen until `token` is set. Every request must send `Authorization: Bearer <token>` (compared in constant time); otherwise `401`.
- Default listen address is `127.0.0.1:9471`. Only bind a wider address behind TLS you control: the token travels in a header.
- `Origin` validation (DNS rebinding defence from the spec): a request with an `Origin` header is refused with `403` unless the origin is `localhost`, `127.0.0.1` or `[::1]`, or is listed in `allowed_origins`. Desktop and CLI clients send no `Origin`.
- Request bodies over 1 MiB get `413`. Tool output is cut with a note before the response would exceed 1 MiB. At most 8 tool calls run at once; more get `503`.

## Settings

| Setting | Default | Meaning |
|---|---|---|
| `listen` | `127.0.0.1:9471` | host:port to bind. Changing it rebinds. |
| `token` | none, required | Bearer token clients must send. |
| `allowed_origins` | empty | Extra browser origins to accept, comma-separated. |

## Tools

| Tool | Arguments | Returns |
|---|---|---|
| `get_status` | none | Current snapshot: CPU, memory, load, disks, network, containers. |
| `list_alerts` | none | Alerts active now. |
| `alert_history` | `from`, `to` (Unix seconds or RFC 3339; default all time, up to now), `limit` (default 100, max 1000) | Past alerts, newest first. |
| `query_series` | `metric` (required), `from`, `to` (Unix seconds or RFC 3339; default last hour), `res` (`auto`, `raw`, `1m`) | Min/avg/max points. |
| `list_nodes` | none | Fleet roster, or this host alone. |
| `list_containers` | none | Docker containers with state, CPU and memory. |

## Connect a client

Use the same token everywhere. The examples assume the default address.

### Claude Code

```bash
claude mcp add --transport http trinetra http://127.0.0.1:9471/mcp \
  --header "Authorization: Bearer <token>"
```

### Claude Desktop

Claude Desktop runs local servers over stdio, so bridge the HTTP endpoint with `mcp-remote` in `claude_desktop_config.json`:

```json
{
  "mcpServers": {
    "trinetra": {
      "command": "npx",
      "args": [
        "-y", "mcp-remote", "http://127.0.0.1:9471/mcp",
        "--header", "Authorization:${TRINETRA_AUTH}"
      ],
      "env": { "TRINETRA_AUTH": "Bearer <token>" }
    }
  }
}
```

### Cursor

In `~/.cursor/mcp.json` (or `.cursor/mcp.json` in a project):

```json
{
  "mcpServers": {
    "trinetra": {
      "url": "http://127.0.0.1:9471/mcp",
      "headers": { "Authorization": "Bearer <token>" }
    }
  }
}
```

To reach a remote host, tunnel the port (`ssh -L 9471:127.0.0.1:9471 host`) rather than exposing it.

## Not included

Resources, prompts, SSE streaming and subscriptions.

## Permissions

<!-- trinetra:permissions -->
- `net.listen` (medium): Opens the HTTP port that serves the Model Context Protocol endpoint.
- `metrics.read` (low): Lets assistants read metric history through the MCP tools.
- `alerts.read` (low): Lets assistants read active alerts and alert history.
- `fleet.read` (low): Lets assistants list fleet nodes and their status.
- `docker.read` (low): Lets assistants list containers.
<!-- /trinetra:permissions -->
