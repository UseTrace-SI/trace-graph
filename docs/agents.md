# Agents

Two things make a coding agent use the code map: the tools have to be
connected, and the agent has to be told when to reach for them. This page
covers the instruction side and the integration with the Trace CLI. Tool
setup is in [MCP server](mcp.md).

## agent-guide

```sh
trace-graph agent-guide                                   # plain text
trace-graph agent-guide --format claude --write CLAUDE.md
trace-graph agent-guide --format cursor --write .cursorrules
trace-graph agent-guide --format agents --write AGENTS.md
```

| Format | Intended file | Content |
| --- | --- | --- |
| `text` (default) | any | a short note: inspect symbols and relationships with trace-graph before editing; prefer `def`, `neighbors`, `impact`, `context` and `inspect` over manual file scanning |
| `claude` | `CLAUDE.md` | a "Trace Workflow Rules" block, then the text guide |
| `cursor` | `.cursorrules` | a "Trace Rules" list, then the text guide |
| `agents` | `AGENTS.md` | a "Trace Agent Workflow Rules" block, then the text guide |

`--strict` appends mandatory rules: consult `context` or `inspect` before
modifying a symbol, check `impact` before changing a signature, treat
unresolved symbols as unknown, and refresh after edits.

`--write FILE` keeps the guidance inside a managed block delimited by
`<!-- trace-graph:begin -->` and `<!-- trace-graph:end -->`:

- If FILE already has the block, only that block is replaced in place.
- If FILE exists without the block, the block is appended and your existing
  text is untouched (CRLF line endings and permissions are preserved; symlinks
  such as `CLAUDE.md -> AGENTS.md` update their target in place).
- If FILE does not exist, it (and any missing parent directories) is created.
- Re-running with the same options is a no-op (`up to date`).

Use `--dry-run` with `--write` to preview the unified diff without writing, or
`--force-overwrite` to replace the entire file with only the managed block
(for example, to recover from hand-damaged markers).

The command needs no repository and no index; the text is fixed. An unknown
format fails with
`unsupported format "x" (expected text, claude, cursor, or agents)`.

### The rule blocks assume the Trace bundle

The `claude`, `cursor` and `agents` blocks are written for the coordinated
Trace setup. Besides the code-map tools `graph_context`, `graph_neighbors`
and `graph_impact`, they tell the agent to call `brain_search` and
`brain_get`, which are tools of the
[trace-brain](https://github.com/UseTrace-SI/trace-brain) MCP server, and
they mention its `<private>` tags and `poison_warnings`. If you run
`trace-graph` on its own, use the `text` format or delete the memory lines.

## Working rules that hold up

Whatever instructions you give, these follow from how the index works:

- **Check freshness and refresh.** Lookup commands answer from the last
  committed index without refreshing it. Run `trace-graph status` or check the
  `freshness` field returned by every MCP tool, then run `trace-graph refresh`
  or call `graph_refresh` when stale or missing (or start the MCP server with
  `--auto-refresh`).
- **Run the tests that matter.** After a change, `graph_tests` (or
  `trace-graph tests --base REF`) lists the tests that can reach it and what
  connects them. It does not run them, and an empty list is not proof that
  nothing tests the code.
- **Use IDs for ambiguous names.** `graph_search` returns an `id` for each
  symbol; pass it to `graph_neighbors` and `graph_impact` when a name is not
  unique.
- **No callers is not proof.** An empty caller list means no *resolved* call.
  Calls through interfaces, dynamic function values, reflection, non-Go
  callbacks, or dependency code may exist (Go calls inside closures are
  attributed to the enclosing function, and calls in package-level variable
  initializers belong to the variable). `health` shows how many call sites are
  unresolved.
- **Check `truncated`, and know where it is missing.** `query --json`,
  `symbols --json`, `impact --json`, `tests --json`, `snapshot`,
  `map --json` and the MCP tools `graph_search`, `graph_def`,
  `graph_neighbors`, `graph_impact`, `graph_tests`,
  `graph_cochange`, `graph_dead_code`, `graph_boundaries`,
  `graph_complexity`, `graph_diagram`, `graph_query` and `graph_map` say
  when a result was cut. `context` and `graph_context`
  do not: they return at most `limit` symbols (20 by default, 50 at most) and
  at most 50 relationships with no flag, and `graph_context` sets `truncated`
  only when the 64 KiB size bound drops entries. A `context` answer with
  exactly `limit` symbols or 50 relationships may be incomplete; narrow it
  with `--path` or a more specific query.

## With the Trace CLI

`trace-graph` is one of the two companions of the
[Trace CLI](https://github.com/UseTrace-SI/trace-cli). When the binary is on
the `PATH` of the Trace daemon:

- **Automatic refresh.** The daemon catches up the code map at startup and
  queues a refresh after completed agent turns and sessions. Bursts are
  coalesced, a refresh has a one-minute deadline, and a failure does not fail
  capture.
- **Context.** `trace context` and the Trace MCP `get_context` tool include
  repository-scoped symbols, relationships and the index time.
- **Plugin dispatch.** `trace graph <command>` runs `trace-graph <command>`
  for the project, for example
  `trace --repo /path/to/repo graph compare --base main --head HEAD`.
- **Review.** `trace review --with-impact` uses
  [`compare --review-evidence`](comparing-revisions.md#review-evidence).

```sh
trace companions refresh          # rebuild memory and code map now
trace companions status --json    # last refresh and its result
trace companions disable-auto     # stop automatic refresh for this project
trace companions enable-auto
```

`TRACE_COMPANIONS=0` in the daemon's environment disables automatic work for
that daemon process; manual refresh keeps working. Restart a running daemon
after installing or upgrading `trace-graph` or changing its `PATH`.

In a Trace project the index is stored at `.trace/graph/graph.db`. A
`.trace-graph/graph.db` that already exists takes precedence, and `--db`
always overrides.

The index describes the checkout at the time it was indexed. It is not a
historical graph for every captured turn; for two commits, use
[`compare`](comparing-revisions.md).

`trace-graph` itself never sends anything anywhere. The Trace CLI is a
separate program with its own sync: with a connection you approved, it can
publish bounded, redacted context snapshots derived from the code index. That
behaviour belongs to the CLI and is documented in its
[companions guide](https://github.com/UseTrace-SI/trace-cli/blob/main/docs/companions.md).

### The protocol

The Trace CLI talks to `trace-graph` through two commands that speak local
JSON protocol 1:

| Command | Purpose |
| --- | --- |
| `trace-graph --db DB --repo ROOT refresh` | index, reporting `{"protocol":1,"status":"ready","symbols_updated":N}` |
| `trace-graph --db DB --repo ROOT context --path FILE --query WORDS --limit 20` | bounded context, with `status` `ready`, `missing_index` or `needs_refresh` |

The same commands are available to any other program that wants a bounded
code map. `trace-graph capabilities` describes the analyzer, languages and
limitations of the binary, and every `context` answer repeats that
description in its `analysis` field.
