# trace-graph

A precomputed code map for coding agents.

`trace-graph` indexes a repository's files, symbols and relationships (calls,
imports, HTTP routes, `implements`/`extends`, interface dispatch) into a local
SQLite database and answers structural questions from that index: where is
this defined, who calls it, what is affected if it changes, what differs
between two commits. Agents get the same lookups plus on-demand indexing as
[MCP](docs/mcp.md) tools, so they can ask for structure instead of spending
tool calls and context on `grep` and file reads.

It is the code-map companion of [Trace](https://usetrace.si), next to the
[`trace`](https://github.com/UseTrace-SI/trace-cli) CLI and
[`trace-brain`](https://github.com/UseTrace-SI/trace-brain), and it also works
on its own in any directory of source code. Licensed under
[Apache-2.0](LICENSE).

## Why

- **Bounded answers.** Lookups read a committed index instead of scanning the
  tree. The agent-facing ones (the MCP tools, `context`, `impact`) have a
  deadline and a size limit, so they cannot flood an agent's context. Most of
  them set `truncated` when a result was cut; `context` is capped without
  saying so (see [agents](docs/agents.md#working-rules-that-hold-up)).
- **Evidence, not guesses.** Every relationship carries how it was resolved:
  `typed` (Go type checker), `lexical` (syntax evidence), `scip` (imported
  from a compiler index), `module`, `dynamic` or `unresolved`. Unresolved and
  dynamic targets are never guessed into edges.
- **Local.** Analysis runs on your machine and opens no network connection.
  The only program it runs is `git`, with lazy fetches disabled. Secret paths,
  dependency trees, files ignored by Git and paths listed in `.traceignore`
  stay out of the index.
- **Incremental.** A refresh re-analyzes only the files that changed and
  replaces them in one transaction; a failed run leaves the previous index
  intact.
- **Pure Go by default.** The default build needs no C toolchain
  (`CGO_ENABLED=0` works). A Tree-sitter analyzer is available as an opt-in
  build tag.

## Install

### With the Trace installer

`trace-graph` ships in the coordinated Trace bundle: `trace`, `trace-brain`
and `trace-graph` built together under one version. The installer downloads
the bundle for your platform (macOS or Linux, amd64 or arm64), verifies its
SHA-256 checksum, and installs the binaries into `~/.local/bin` without sudo
and without editing shell profiles.

```sh
curl -fsSL https://usetrace.si/install.sh | sh
export PATH="$HOME/.local/bin:$PATH"
trace-graph version
```

To pin a published bundle, pass its version to the installer. This example
uses 0.0.3. The workspace support described below requires a build whose
`trace-graph capabilities` reports `inventory-v24`.
The [language guide](docs/languages.md) covers JavaScript and TypeScript
calls in templates and defaults, block-local helpers, generated JavaScript
that imports TypeScript paths and forwarded exports.

```sh
curl -fsSL https://usetrace.si/install.sh | sh -s -- --version v0.0.3
```

`trace-graph version` prints `trace-graph 0.0.3` for that example.
The 0.0.3 Windows archives include `trace-graph.exe`, and the hosted
PowerShell installer installs it; Windows remains a preview. See
[installation](docs/install.md) for options, including `--install-dir`.

### From a clone

Requires Go 1.26 or newer and, for indexing Git checkouts, `git`. The module
selects toolchain `go1.27.5`, which the `go` command downloads on its own when
the local one is older.

```sh
git clone https://github.com/UseTrace-SI/trace-graph.git
cd trace-graph
go build -o trace-graph ./cmd/trace-graph
```

An unstamped build reports `trace-graph dev`. Do not use
`go install ...@latest`; build from a clone or use the installer.

### Tree-sitter build (optional)

```sh
CGO_ENABLED=1 go build -tags treesitter -o trace-graph ./cmd/trace-graph
```

This needs a C compiler, because the Tree-sitter grammars are C. The two
builds are different analyzers, not a superset of each other:

| | Default build (`inventory-v24`) | `-tags treesitter` (`treesitter-v12`) |
| --- | --- | --- |
| Toolchain | pure Go | cgo and a C compiler |
| Languages | 34 (see below) | Go, Python, JavaScript, TypeScript, Rust, Java, C, C++, Ruby |
| Declarations | Go AST; declaration-aware lexical analysis; line-level inventory | Tree-sitter grammar nodes |
| Call targets | resolved where the evidence is unambiguous (Go type checker, explicit imports) | observed, always `unresolved` |
| In the Trace bundle | yes | no |

`neighbors`, `impact` and the other call-graph lookups depend on resolved
calls, so they return callers only with the default build.
`trace-graph capabilities` reports which analyzer a binary contains.

## Quick start

```sh
cd /path/to/repo
trace-graph analyze                              # build or refresh the index
trace-graph analyze --watch                      # keep refreshing it after edits
trace-graph query analyze repo                   # ranked symbol search
trace-graph def AnalyzeRepo                      # definitions with signatures
trace-graph neighbors AnalyzeRepoReport          # definitions and direct callers
trace-graph impact AnalyzeRepoReport --depth 2   # transitive callers
trace-graph impact Execute --direction callees --paths
trace-graph tests --base main                    # tests that can reach a change, and why
trace-graph query --where kind=method --limit 5  # exact field filters
trace-graph map --tokens 512                     # token-budgeted repository map
trace-graph status                               # check index freshness
trace-graph health                               # coverage and resolution counts
```

Output from this repository:

```console
$ trace-graph analyze
analyzed 884 symbols
$ trace-graph query analyze repo --limit 3
internal/graph/index.go:64  func  AnalyzeRepo
internal/graph/index.go:154  func  analyzeRepo
internal/graph/incremental_test.go:60  method  analyze
$ trace-graph def AnalyzeRepo
internal/graph/index.go:64  [func] func AnalyzeRepo(repo string, db *sql.DB) (int, error)
$ trace-graph impact Execute --direction callees --depth 2 --limit 3 --paths
callees of Execute (internal/cli/root.go:116), indexed 1796536764388:
  depth 1  internal/cli/root.go:27  newRoot [func]
    Execute → newRoot
  depth 2  internal/cli/agent_guide.go:11  agentGuideCmd [func]
    Execute → newRoot → agentGuideCmd
  depth 2  internal/cli/changes.go:27  changesCmd [func]
    Execute → newRoot → changesCmd
Partial result: depth or result limit reached.
```

Used on its own, `analyze` resolves the Git working-tree root (so running from
a subdirectory shares one index), writes the index to `.trace-graph/graph.db`
inside the repository, and excludes it locally via `.git/info/exclude` without
editing `.gitignore`. Override the location with `--db` or `$TRACE_GRAPH_DB`.
Lookups never create or refresh an index: check staleness with `status`, run
`analyze` (or `refresh`, which reports JSON) again after code changes, or keep
`trace-graph analyze --watch` running and it re-indexes after a debounced
change (Ctrl-C stops it).

## Languages and precision

| Precision | Languages | What is indexed |
| --- | --- | --- |
| Type-checked | Go | Declarations with extents. Calls resolved across local modules by `go/types`, including [workspaces selected by a root `go.work`](docs/languages.md#go). Syntax evidence where types are unknown. `implements` and interface `dispatch` edges. net/http, gorilla, chi, gin and echo routes. |
| Declaration-aware lexical | TypeScript, JavaScript, Python, Rust, Java | Declarations with extents and containers. Calls resolved through same-file declarations and explicit imports. Imports resolved to repository files, including `tsconfig.json` path aliases. `extends`/`implements`. Express/Hono and FastAPI/Flask routes. |
| Lexical inventory | C, C++, Ruby, C#, Kotlin, Swift, Scala, Dart, PHP, Lua, R, SQL, shell, Haskell, Elixir, Erlang, Clojure, CUE, Groovy, HCL/Terraform, Julia, OCaml, Objective-C, Perl, Protobuf, Zig | Line-level declarations. No calls. |
| SCIP import | any language with a [SCIP](docs/scip.md) indexer | Compiler-resolved symbols, reference edges and `implements` edges from an index file. |

Standard-library and dependency code is never loaded, so calls into them stay
unresolved by design. YAML and other configuration files are not indexed.
[Languages and precision](docs/languages.md) has the extension list, the
resolution rules and the known limitations of each analyzer.

## Workflows

**Find and read symbols.** `query` ranks by name: an exact name first, then
names starting with a word, then relevance over split identifier words
(`analyze` finds `AnalyzeRepo` and `analyzeFile`; `http` finds
`parse_http_request`). `def` lists definitions with signatures and `symbols`
lists everything. `context` returns bounded JSON with symbols and the
relationships that touch them.

**Who calls this, and what does it affect?** `neighbors` shows direct callers.
`impact` walks resolved call edges transitively in either direction, with
`--paths` for the route to each result and `--include-dispatch` to follow
interface calls to their possible implementations.

**Inspect a change.**

```sh
trace-graph inspect changes                         # symbols touched by uncommitted hunks
trace-graph inspect trace-path Execute versionCmd   # shortest call path between two symbols
trace-graph inspect dead-code                       # symbols with no resolved caller
trace-graph inspect boundaries                      # packages and cross-package calls
trace-graph cochange                                # files that change together in Git history
```

`dead-code` lists uncalled functions and methods with `high` or `low`
confidence, skipping entry points, tests, exported Go package API, route
handlers, and referenced function/method values; pass `--all` for
low-confidence candidates and `--exclude GLOB` to filter paths.

**Compare revisions.** `compare --base main --head HEAD` analyzes two local
commits from Git objects in memory, without touching the checkout, the Git
index or the stored code map, and reports added, removed, moved, renamed and
changed symbols. See [comparing revisions](docs/comparing-revisions.md).

**Reports.**

```sh
trace-graph report                                 # Markdown to stdout
trace-graph report --format html -o report.html    # self-contained offline page
trace-graph viz -o graph.html                      # interactive graph explorer
```

The HTML files embed their data, load nothing from the network and can be
opened from disk. See [inspection and reports](docs/inspect-and-reports.md).

**Agent instructions.** `trace-graph agent-guide --format claude|cursor|agents`
prints a ready-made block for `CLAUDE.md`, `.cursorrules` or `AGENTS.md`;
`--write FILE` updates a managed block in place (preserving your other notes),
with `--dry-run` and `--force-overwrite`. See [agents](docs/agents.md).

Every command and flag is in the [command reference](docs/commands.md).

## MCP server

`trace-graph mcp` serves the index of one repository over stdin/stdout. The 13
lookup tools are read-only and bounded, and every result reports index
`freshness`; `graph_refresh` updates or creates the index incrementally on
demand, and `--auto-refresh` refreshes a stale or missing index automatically
before lookups.

| Tool | Purpose |
| --- | --- |
| `graph_search` | ranked symbol search, optionally within one file |
| `graph_def` | definitions of an exact symbol name |
| `graph_neighbors` | definitions and direct callers |
| `graph_impact` | transitive callers or callees |
| `graph_tests` | tests that can reach the code at a line, and why |
| `graph_context` | symbols plus the relationships touching them |
| `graph_cochange` | files that change together in Git history |
| `graph_dead_code` | uncalled functions and methods with confidence and exclusions |
| `graph_boundaries` | package boundaries and cross-boundary calls |
| `graph_complexity` | functions ranked by a graph-only complexity heuristic |
| `graph_diagram` | Mermaid or Graphviz DOT export of the graph |
| `graph_query` | read-only ad hoc query with field filters and limits |
| `graph_map` | token-budgeted repository map with omission counts |
| `graph_refresh` | incrementally update or create the local index (1–60s budget) |

Client configuration:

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

With Claude Code:

```sh
claude mcp add trace-graph -- trace-graph --repo /path/to/repo mcp
```

By default lookup tools read the last committed index without modifying it;
call `graph_refresh` when `freshness.state` is `stale` or `missing_index`, or
start the server with `--auto-refresh`. Inputs, outputs and limits are in
[MCP server](docs/mcp.md).

## With the Trace CLI

When `trace-graph` is on the `PATH` of the Trace daemon, Trace refreshes the
code map after completed agent turns, and `trace context` and its MCP
`get_context` tool include repository-scoped symbols, relationships and the
index time. `trace companions refresh` rebuilds it on demand,
`trace companions status` shows the last refresh, and `trace graph <command>`
runs any `trace-graph` command for the project. In a Trace project the index
lives at `.trace/graph/graph.db`. See
[agents](docs/agents.md#with-the-trace-cli).

## Incremental indexing and performance

A refresh skips every file whose size, modification time, inode change time,
device and inode are unchanged, hashes the rest, and re-analyzes only files
whose content changed. Relationship targets are then recomputed for the
repository, which is why a one-file edit costs more than a no-change refresh.

Measured on 2026-12-06 with the default build of this commit on an Intel Core
i7-13620H (16 threads, 62 GiB RAM, NVMe, ext4), Ubuntu 24.04, Go 1.27.4,
Git 2.43. The machine was shared with other builds during every run; the
table is the run at load average 13 to 23 on 16 threads, so an idle machine
should be faster.

| Repository | Indexed | Cold index | No change | One Go file edited | Peak memory | Index size |
| --- | --- | --- | --- | --- | --- | --- |
| [trace-cli](https://github.com/UseTrace-SI/trace-cli) at `29de899` | 490 files (453 Go files, 2.6 MB), 3,476 symbols | 2.1–2.8 s | 0.03–0.05 s | 0.9–1.0 s | 97 MB | 52 MB |
| Python 3.12 standard library | 568 files (10.7 MB), 16,245 symbols | 5.6–7.8 s | 0.07 s | not measured | 82 MB | 81 MB |
| Go 1.27.4 `src/cmd` | 2,035 files (30.6 MB of Go), 53,763 symbols | 26–36 s | 0.15–0.44 s | not measured | 621 MB | 476 MB |

Commands: `trace-graph --repo REPO --db /tmp/idx/graph.db analyze`, timed with
`/usr/bin/time`, with the index directory deleted before each cold run. Peak
memory is the highest seen in any run. On the trace-cli index, `query`,
`def`, `impact`, `neighbors`, `context` and `health` each returned in under
0.2 s.

Load matters: an earlier run of the same commands at load average 35 to 42
took about twice as long (4.6–5.8 s, 7.2–15.4 s and 50–56 s cold). Indexing
has a fixed one-minute deadline, and the largest tree came within seconds of
it in that run; see [indexing](docs/indexing.md#performance) for both runs,
the full method and what happens at the limits.

## Data location

| Situation | Index path |
| --- | --- |
| `--db PATH` | `PATH` |
| `$TRACE_GRAPH_DB` (when `--db` is omitted) | `$TRACE_GRAPH_DB` |
| Default | `<repo>/.trace-graph/graph.db` |
| Trace project (`<repo>/.trace/trace.db` exists and there is no `.trace-graph/graph.db`) | `<repo>/.trace/graph/graph.db` |

The index is derived data. `trace-graph` creates its directory readable only
by the owner. It holds file paths, symbol names, signatures (declaration
lines), relationships and content hashes, not whole files. Deleting it is
safe: `trace-graph analyze` rebuilds it.

## Troubleshooting

- **`read index (run trace-graph refresh first)`**: no index exists yet for
  this repository and database path. Run `trace-graph analyze`.
- **`ambiguous symbol; use the symbol ID from context`**: several symbols
  share the name. Pass the ID that `query --json` prints, such as
  `internal/cli/root.go:Execute:116`.
- **No callers listed**: the call is unresolved (see `health`), or the binary
  is a Tree-sitter build.
- **`index in progress in another process (or analysis deadline exceeded)`**:
  another `analyze` holds the writer, or the run did not finish inside the
  one-minute indexing deadline. The previous index is intact; retry.
- **`compare` fails on a shallow or partial clone**: comparisons use local Git
  objects only. Git 2.45 and newer is run with `--no-lazy-fetch`; older
  releases get the `GIT_NO_LAZY_FETCH` environment fallback, so a missing
  object is an error and never a download.

More in [troubleshooting](docs/troubleshooting.md).

## Documentation

| Document | Contents |
| --- | --- |
| [Installation](docs/install.md) | installer options, building from source, the Tree-sitter build, shell completion |
| [Command reference](docs/commands.md) | every command, flag, output shape and limit |
| [Languages and precision](docs/languages.md) | extensions, analyzers, resolution rules, limitations |
| [Indexing](docs/indexing.md) | what is indexed and excluded, `.traceignore`, incremental refresh, integrity, limits, performance |
| [MCP server](docs/mcp.md) | client setup, tool inputs and outputs |
| [Agents](docs/agents.md) | agent-guide formats, use with the Trace CLI |
| [Inspection and reports](docs/inspect-and-reports.md) | `inspect`, `cochange`, `report`, `viz` |
| [Comparing revisions](docs/comparing-revisions.md) | `snapshot`, `changes`, `compare`, rename detection, review evidence |
| [SCIP import](docs/scip.md) | importing compiler-grade indexes |
| [Troubleshooting](docs/troubleshooting.md) | errors and what to do about them |
| [Changelog](CHANGELOG.md) | release notes |

## Contributing

See [CONTRIBUTING.md](CONTRIBUTING.md) for the build, test and lint commands
that CI runs. Report security issues privately as described in
[SECURITY.md](SECURITY.md).

## Licence

[Apache-2.0](LICENSE).
