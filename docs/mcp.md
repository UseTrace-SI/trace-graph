# MCP server

`trace-graph mcp` serves the code map of one repository to a
[Model Context Protocol](https://modelcontextprotocol.io) client over
stdin/stdout. It gives an agent structured lookups (search, definitions,
callers, impact, relevant tests, context, co-change, dead code, boundaries, complexity,
diagrams, ad hoc queries and a token-budgeted repository map) without
shelling out.

```sh
trace-graph --repo /path/to/repo mcp
```

## What to expect

- **Read-only lookups, explicit refresh.** The 13 lookup tools are annotated
  read-only and idempotent, and none reaches outside the repository's index
  and Git history. By default they open the last committed index generation
  without modifying it. The `graph_refresh` tool (annotated non-read-only,
  non-destructive, idempotent) updates or creates the local index on demand,
  and starting the server with `--auto-refresh` refreshes a stale or missing
  index before lookups.
- **Repository-scoped.** The server answers for `--repo` only. Symbol IDs are
  returned in the short `<file>:<name>:<line>` form.
- **Bounded.** Each call has a two-second deadline (ten seconds for
  `graph_cochange` and `graph_tests`) and returns at most 64 KiB of structured JSON. Beyond
  that, trailing entries are dropped and the result carries
  `truncated: true`. Every list tool except `graph_context` also sets
  `truncated` when its own `limit` cut the list; `graph_context` does not
  (see [results](#results)). `graph_diagram` renders within a third of the
  byte bound (and trims trailing lines if JSON escaping still overflows), and
  `graph_map` reports omitted files and symbols and trims `files` and `map`
  lines if needed to stay within 64 KiB.
- **Freshness on every result.** Every tool result includes a `freshness`
  object (`state`: `fresh`, `stale`, `missing_index`, or `unknown`, with
  `changed_files`, `added_files`, `removed_files`, up to 10 `paths`, `reason`,
  `indexed_at`, and `checked_at`) cached for 2 seconds and invalidated on
  refresh. Check `freshness.state` and call `graph_refresh` when stale or
  missing, or start the server with `--auto-refresh`.
- **Untrusted-data framing & fault containment.** The server's MCP
  `instructions` tell clients to treat all repository symbol names,
  signatures, file paths, and comments as untrusted quoted data rather than
  instructions. Malformed JSON-RPC lines are rejected with protocol errors
  without ending the session, and handler panics are contained as tool errors.
- **Local.** The server makes no network connection. The only program it
  runs is `git`, for freshness checks, `graph_refresh` / `--auto-refresh`, and
  `graph_cochange`.

Run `trace-graph analyze` (or `refresh`), call `graph_refresh`, or start the
server with `--auto-refresh` (`trace-graph --repo /path/to/repo mcp
--auto-refresh`). When the Trace daemon manages the repository, it refreshes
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
| `graph_tests` | `file` and `lines` (required; `42`, `40-58` or several separated by commas), `depth` 1–10 (5), `limit` 1–50 (20) for each declaration | tests that can reach the code and why, as [`tests --json`](commands.md#tests) |
| `graph_context` | `query`, `path`, `limit` 1–50 (20), `semantic` | protocol-1 context, as [`context`](commands.md#context) |
| `graph_cochange` | `max_count` 1–1000 (200), `limit` 1–50 (20) | co-changing file pairs, as [`cochange`](commands.md#cochange) |
| `graph_dead_code` | `include_low_confidence`, `exclude` (up to 16 globs), `limit` 1–200 (50) | dead code candidates with confidence, as [`inspect dead-code`](commands.md#inspect-dead-code) |
| `graph_boundaries` | `limit` 1–200 (50), applied to each list | boundaries and cross-boundary calls, as [`inspect boundaries`](commands.md#inspect-boundaries) |
| `graph_complexity` | `limit` 1–200 (50) | ranked functions, as [`inspect complexity`](commands.md#inspect-complexity) |
| `graph_diagram` | `format` (`mermaid` or `dot`), `limit` 1–500 (200) | Mermaid or Graphviz DOT text, as [`viz --format`](commands.md#viz) |
| `graph_query` | `query`, `where` (up to 8), `limit` 1–200 (50) | filtered symbols, as [`query --where`](commands.md#query) |
| `graph_map` | `tokens` 1–4000 (1000) | token-budgeted repository map, as [`map`](commands.md#map) |
| `graph_refresh` | `max_seconds` 1–60 (60) | updates or creates the local index from changed working-tree files |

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
  "callers": [{"id": "internal/graph/index.go:AnalyzeRepoContext:71", "file": "internal/graph/index.go", "name": "AnalyzeRepoContext", "kind": "func", "line": 71, "signature": "...", "symbol": "AnalyzeRepoContext", "call_file": "internal/graph/index.go", "call_line": 74}],
  "truncated": false
}
```

A caller carries the caller's declaration (`id`, `file`, `name`, `kind`,
`line`, `signature`) and the call site (`symbol` as written, `call_file`,
`call_line`).

`graph_impact` returns `repo`, `symbol`, `direction`, `depth`,
`include_dispatch`, `indexed_at`, `nodes` (symbols with `distance` and
`via`), `truncated`, `deadline_exceeded` and `analysis`.

`graph_tests` returns the report of [`tests --json`](commands.md#tests) with
at most `limit` tests for each declaration. To stay within 64 KiB it lists
fewer tests, then fewer declarations: the lines of those left out are in
`skipped` with the reason `limit`, and `truncated` is set. A listed test can
reach the code; it has not been run. A file that changed since it was indexed
is an error that asks for `graph_refresh`.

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

`graph_dead_code` returns `repo`, `symbols` (each a symbol with `confidence`
and, for low confidence, `reason`), `low_confidence_omitted` and
`truncated`. `graph_boundaries` returns `repo`, `boundaries`
(`name`, `symbols`), `cross_boundary_calls` (`from_symbol`, `to_symbol`,
`from_boundary`, `to_boundary`, `file`, `line`) and `truncated`.
`graph_complexity` returns `repo`, `metric` (the heuristic's definition),
`symbols` (each with `callers`, `callees`, `dispatch` and `score`) and
`truncated`.

`graph_diagram` returns `repo`, `format`, `diagram` (the text) and
`truncated`. The diagram is rendered within a third of the 64 KiB bound, so
the JSON envelope and its escaping always fit.

`graph_query` returns the same shape as `graph_search`. `graph_map`
returns `protocol`, `repo`, `tokens` (the budget), `used_tokens`, `files`
(each with `file`, `symbols` and `score`), `symbols` (included),
`omitted_files`, `omitted_symbols`, `truncated` and `map` (the text).
`used_tokens` is an estimate of four bytes per token, not a model
tokenizer.

`graph_refresh` returns `repo`, `status`, `files`, `read`, `analyzed`,
`symbols_updated`, optional `file_warnings`, optional `truncated` (when
`file_warnings` were trimmed to fit 64 KiB), and `freshness`. Every tool
result also carries `freshness` (`state`, `changed_files`, `added_files`,
`removed_files`, optional `paths`, optional `reason`, `indexed_at`, and
`checked_at`), and symbol entries include `end_line` when available.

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
