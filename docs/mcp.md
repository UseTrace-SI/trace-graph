# MCP server

`trace-graph mcp` serves the code map of one repository to a
[Model Context Protocol](https://modelcontextprotocol.io) client over
stdin/stdout. It gives an agent structured lookups (search, definitions,
callers, impact, context, co-change) without shelling out.

```sh
trace-graph --repo /path/to/repo mcp
```

## What to expect

- **Read-only.** Every tool is annotated read-only and idempotent, and none
  reaches outside the repository's index and Git history. The server opens
  the last committed index generation for each call. It never creates,
  migrates or refreshes the index.
- **Repository-scoped.** The server answers for `--repo` only. Symbol IDs are
  returned in the short `<file>:<name>:<line>` form.
- **Bounded.** Each call has a two-second deadline (ten seconds for
  `graph_cochange`) and returns at most 64 KiB of structured JSON. Beyond
  that, trailing entries are dropped and the result carries
  `truncated: true`. `graph_search`, `graph_def`, `graph_neighbors`,
  `graph_impact` and `graph_cochange` also set `truncated` when their own
  `limit` cut the list; `graph_context` does not (see
  [results](#results)).
- **Local.** The server makes no network connection. The only program it
  runs is `git`, for `graph_cochange`.

Run `trace-graph analyze` (or `refresh`) before starting the server and after
the code changes. When the Trace daemon manages the repository, it refreshes
the index after completed agent turns; see
[agents](agents.md#with-the-trace-cli).

## Client setup

Most clients take a JSON entry with a command and arguments:

```json
{
  "mcpServers": {
    "trace-graph": {
      "command": "trace-graph",
      "args": ["--repo", "/path/to/repo", "mcp"]
    }
  }
}
```

Use an absolute path for `command` if `trace-graph` is not on the `PATH` the
client starts servers with. Add `"--db", "/path/to/graph.db"` before `"mcp"`
when the index is not in its default location.

With Claude Code:

```sh
claude mcp add trace-graph -- trace-graph --repo /path/to/repo mcp
```

The server identifies itself as `trace-graph` with the binary's version.

## Tools

| Tool | Input | Returns |
| --- | --- | --- |
| `graph_search` | `query` (required), `path`, `limit` 1–50 (default 20) | ranked symbols, as [`query`](commands.md#query) |
| `graph_def` | `name` (required, exact), `limit` 1–50 (20) | definitions with signatures, as [`def`](commands.md#def) |
| `graph_neighbors` | `symbol` (required; name or ID), `limit` 1–50 (20), applied to definitions and callers separately | definitions and direct callers, as [`neighbors`](commands.md#neighbors) |
| `graph_impact` | `symbol` (required; name or ID), `direction` (`callers`, `callees` or `both`), `depth` 1–20 (3), `limit` 1–200 (50), `include_dispatch` | transitive report, as [`impact --json`](commands.md#impact) |
| `graph_context` | `query`, `path`, `limit` 1–50 (20), `semantic` | protocol-1 context, as [`context`](commands.md#context) |
| `graph_cochange` | `max_count` 1–1000 (200), `limit` 1–50 (20) | co-changing file pairs, as [`cochange`](commands.md#cochange) |

Unknown arguments are rejected. Note that `graph_impact` has tighter limits
than the `impact` command (200 symbols instead of 1,000, default 50).

### Results

Results are returned as structured content. Shapes, shortened:

`graph_search` and `graph_def`:

```json
{
  "repo": "/path/to/repo",
  "symbols": [
    {
      "id": "internal/graph/index.go:AnalyzeRepo:64",
      "file": "internal/graph/index.go",
      "name": "AnalyzeRepo",
      "kind": "func",
      "line": 64,
      "signature": "func AnalyzeRepo(repo string, db *sql.DB) (int, error)"
    }
  ],
  "truncated": false
}
```

`graph_neighbors`:

```json
{
  "repo": "/path/to/repo",
  "definitions": [{"id": "internal/graph/index.go:AnalyzeRepoReport:102", "file": "internal/graph/index.go", "name": "AnalyzeRepoReport", "kind": "func", "line": 102, "signature": "..."}],
  "callers": [{"symbol": "AnalyzeRepoContext", "file": "internal/graph/index.go", "line": 71}],
  "truncated": false
}
```

`graph_impact` returns `repo`, `symbol`, `direction`, `depth`,
`include_dispatch`, `indexed_at`, `nodes` (symbols with `distance` and
`via`), `truncated`, `deadline_exceeded` and `analysis`.

`graph_context` returns `protocol`, `repo`, `status`, `indexed_at`,
`symbols`, `relations` and `analysis`;
each relation has `kind`, `resolution`, `file`, `line`, `from_symbol`,
`from_symbol_id`, `to_symbol` and, when resolved, `to_symbol_id`. Unlike the
other tools it does not report its own caps: it returns at most `limit`
symbols and at most 50 relations without a flag, and `truncated` appears
only when the 64 KiB bound dropped entries.

`graph_cochange`:

```json
{
  "repo": "/path/to/repo",
  "commits_scanned_max": 200,
  "pairs": [{"a": "internal/graph/index.go", "b": "internal/store/store.go", "count": 12}],
  "truncated": false
}
```

### Errors

A failed call is a normal tool result with `isError: true` and a text
message, for example `limit must be 1-50`, or
`ambiguous symbol; use the symbol ID from context` when a name matches
several symbols. Pass the `id` from `graph_search` in that case. A missing
index is reported the same way by the lookup tools, and as
`"status": "missing_index"` by `graph_context`.

## Telling the agent to use it

Agents use tools they are told about. `trace-graph agent-guide` prints
instruction blocks for `CLAUDE.md`, `.cursorrules` and `AGENTS.md`; see
[agents](agents.md).
