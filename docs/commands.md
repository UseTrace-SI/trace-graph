# Command reference

Every command and flag of `trace-graph`, checked against the binary's
`--help` output. Run `trace-graph <command> --help` for the same information
at the terminal.

```text
trace-graph [--repo DIR] [--db FILE] <command> [flags]
```

| Group | Commands |
| --- | --- |
| Index | [`analyze`](#analyze), [`refresh`](#refresh), [`import-scip`](#import-scip) |
| Look up | [`query`](#query), [`symbols`](#symbols), [`def`](#def), [`neighbors`](#neighbors), [`impact`](#impact), [`context`](#context), [`map`](#map) |
| Inspect | [`inspect changes`](#inspect-changes), [`inspect trace-path`](#inspect-trace-path), [`inspect dead-code`](#inspect-dead-code), [`inspect boundaries`](#inspect-boundaries), [`inspect complexity`](#inspect-complexity), [`cochange`](#cochange), [`status`](#status), [`health`](#health) |
| Report | [`report`](#report), [`viz`](#viz) |
| Compare | [`snapshot`](#snapshot), [`changes`](#changes), [`compare`](#compare) |
| Agents | [`mcp`](#mcp), [`agent-guide`](#agent-guide) |
| Other | [`capabilities`](#capabilities), [`version`](#version), [`completion`](#completion), `help` |

## Global flags

| Flag | Default | Meaning |
| --- | --- | --- |
| `--repo DIR` | `.` (Git root when omitted) | Repository root. When omitted inside a Git checkout, resolves upward to the Git working-tree root so subdirectories share one index. An explicit `--repo` is used as given. Made absolute, with symbolic links resolved; that canonical path identifies the repository in the index. |
| `--db FILE` | `$TRACE_GRAPH_DB`, else see below | Index database path. |

Without `--db`, `$TRACE_GRAPH_DB` is used when set; otherwise the index is
`<repo>/.trace-graph/graph.db`. If that file does not exist and
`<repo>/.trace/trace.db` does (a Trace project), it is
`<repo>/.trace/graph/graph.db`. A pre-existing `.trace-graph/graph.db` keeps
taking precedence, so local data is not orphaned.

`version`, `capabilities` and `agent-guide` do not touch a repository and run
anywhere.

## Conventions

**Which commands write.** `analyze`, `refresh` and `import-scip` create,
migrate and write the index (and add a local `.git/info/exclude` entry when
the index sits inside a Git working tree). `mcp` writes only when the client
calls `graph_refresh` or when started with `--auto-refresh`. `compare` uses
in-memory databases only. `report`, `viz` and `agent-guide --write` write the
output file you name. Everything else opens the index read-only: it never
creates or migrates it, and it answers from the last committed generation
while a refresh is running.

**Symbol IDs.** A symbol is stored as
`<sha256 of the repository path>:<file>:<name>:<line>`, so several
repositories can share one database. Output scoped to one repository
(`context`, `impact --json`, `--json` lists, `inspect`, `report` and the MCP
tools) shows the ID without the 64-character hash, as `<file>:<name>:<line>`.
Commands that take `<symbol-or-id>` accept a name or either ID form.
`snapshot`, `changes` and `compare` keep the stored form.

**Ambiguous names.** `impact` and `inspect trace-path` need exactly one
symbol. When a name matches several, they fail with
`ambiguous symbol; use the symbol ID from context`; pass the ID instead.

**JSON.** Machine-readable output is one JSON object per command (NDJSON for
`snapshot`) with `"protocol": 1`. Signatures are cut at 2,048 characters.

**Errors.** A failing command exits with status 1 and prints the error on
stderr, followed by the command's usage text (`compare` prints only the
error). Empty results are not errors: when nothing matches, `query` and `def`
print nothing, `neighbors` prints empty lists, and all three exit 0.

## Index

### analyze

```text
trace-graph analyze [--watch] [--interval D] [--debounce D]
```

Indexes the repository. The first run analyzes every source file; later runs
re-analyze only files whose content changed and remove files that are gone.
Prints `analyzed N symbols`, where N counts the symbols written for the files
analyzed by this run (0 when nothing changed), and one `warning: <path>:
<text>` line on stderr per file whose analysis was incomplete (the first 100
such files).

The whole generation is committed in one transaction within a one-minute
deadline. A failed run leaves the previous generation in place. See
[indexing](indexing.md).

| Flag | Default | Meaning |
| --- | --- | --- |
| `--watch` | off | Keep running: poll the working tree, then re-index after changes. |
| `--interval D` | `1s` | How often `--watch` checks the working tree. |
| `--debounce D` | `500ms` | How long a change must stay quiet before `--watch` re-indexes. |

With `--watch`, the command indexes once, prints
`watching <repo> for changes (every <interval>, debounce <debounce>); press
Ctrl-C to stop`, and then polls the same source inventory indexing uses
(`CheckFreshness`: one listing plus a stat per source, with changed sources
hashed). A burst of edits is coalesced: the index is refreshed only after the
set of changed, added and removed files has been stable for the debounce
period. Each refresh takes the SQLite writer for its own transaction, so
lookups keep answering from the last committed generation, and a failed
refresh is reported as `warning: re-index failed: ...` while watching
continues. Ctrl-C or SIGTERM stops it with exit status 0 after any in-flight
refresh rolls back or commits. It needs no Trace daemon and works in any
source directory.

### refresh

```text
trace-graph refresh
```

The same indexing run as `analyze`, reporting JSON for programs:

```json
{"protocol":1,"status":"ready","symbols_updated":0}
```

`file_warnings` (an array of `{path, warning}`) is added when files have
warnings. This is the command the Trace CLI runs.

### import-scip

```text
trace-graph import-scip <file.scip> [--json]
```

Imports symbols, reference edges and `implements` edges from a binary
[SCIP](scip.md) index into the index database, with resolution `scip`.

| Flag | Meaning |
| --- | --- |
| `--json` | Print `{"documents","symbols","relations","implements"}` and `truncated` when a limit was reached, instead of a sentence. |

Read [SCIP import](scip.md) before combining it with `analyze`: the import is
not incremental.

## Look up

### query

```text
trace-graph query [words] [--where FILTER] [--limit N] [--json]
```

Ranked symbol search, optionally narrowed by exact field filters. All
arguments are joined into one query of up to 4,096 bytes; the first 16 words
(runs of letters, digits and `_`) are used, and punctuation and full-text
operators are never interpreted.

`--where` is a read-only filter over the index: `field<op>value`, where
`field` is `file`, `name`, `kind` or `line`. String fields accept `=` and
`!=`; `line` also accepts `<`, `<=`, `>` and `>=`. Repeat `--where` to AND
filters; at most 8 apply. Values may be quoted to contain spaces, and are
always bound as SQL parameters, never interpolated. With `--where`,
`--limit` defaults to 100 and is capped at 1000; without it, `0` still lists
every match. A filtered query has a two-second deadline. Words and filters
combine, so
`query analyze --where kind=func --where file=internal/cli/root.go` ranks the
matches and then keeps only that file's functions.

A word matches a symbol whose name or split identifier words start with it,
or whose name, words or signature contain it. Identifiers are split at
camelCase, snake_case and letter/digit boundaries when a symbol is written
(`HTTPServer` → `HTTP Server`, `utf8Decode` → `utf 8 Decode`), so `analyze`
finds `AnalyzeRepo` and `analyzeFile`, `repo` finds `AnalyzeRepoContext`, and
`http` finds `parse_http_request`. Results are ordered: an exact
(case-insensitive) name, then names starting with a word, then BM25 relevance
with names weighted over split words over signatures.

| Flag | Default | Meaning |
| --- | --- | --- |
| `--where FILTER` | none | Read-only filter `field<op>value`; repeatable, at most 8. |
| `--limit N` | `0` | Maximum symbols; `0` lists every match (100 with `--where`, capped at 1000). |
| `--json` | off | One object: `repo`, `symbols` (`id`, `file`, `name`, `kind`, `line`, optional `end_line`, `signature`) and `truncated` when `--limit` cut the list. |

Text output is `file:line  kind  name`.

### symbols

```text
trace-graph symbols [--limit N] [--json]
```

Lists indexed symbols in file and line order as `file:line  kind  name`.
`--limit` (default `0`, all) and `--json` behave as for `query`.

### def

```text
trace-graph def <name> [--json]
```

Lists every definition of an exact symbol name as
`file:line  [kind] signature`. Overloads and same-named symbols in different
files are all listed.

With `--json`, prints one protocol-1 object instead: `repo` and `definitions`,
each a symbol with `id` (the short `<file>:<name>:<line>` form), `file`,
`name`, `kind`, `line` and `signature`. An empty result is
`"definitions": []`, not an error.

### neighbors

```text
trace-graph neighbors <symbol-or-id> [--json]
```

Prints the definitions of a symbol and its direct callers: call sites
resolved to it and interface dispatch sites that may reach it. Unresolved
calls are never listed as callers.

```console
$ trace-graph neighbors AnalyzeRepoReport
definitions:
  internal/graph/index.go:102  func
callers (neighbors):
  TestAnalyzeRepoDropsCollidingDeclarationsWithWarning  internal/graph/collision_test.go:56
  analyze  internal/graph/incremental_test.go:62
  AnalyzeRepoContext  internal/graph/index.go:71
```

Each caller line is `caller  file:line` of the call site (output shortened
here).

With `--json`, prints one protocol-1 object instead: `repo`, `definitions`
(the same symbol fields as `def`) and `callers`, each a symbol too (`id`,
`file`, `name`, `kind`, `line` and `signature` of the caller's declaration)
plus `symbol` (the caller's name as written at the call site), `call_file` and
`call_line` (the site itself). Both lists are `[]` when empty, not an error.

### impact

```text
trace-graph impact <symbol-or-id> [flags]
```

Walks resolved call edges transitively, breadth-first, from one symbol.

| Flag | Default | Meaning |
| --- | --- | --- |
| `--direction` | `callers` | `callers` (what depends on it), `callees` (what it depends on) or `both`. |
| `--depth` | `3` | Maximum graph distance, 1–20. |
| `--limit` | `200` | Maximum returned symbols, 1–1000. |
| `--include-dispatch` | off | Also follow interface dispatch edges to possible implementations. |
| `--paths` | off | Show the shortest traversal path to each result. |
| `--json` | off | Protocol-1 report. |

The walk detects cycles, stays inside the repository and has a two-second
deadline. When depth or limit cut the result, the report has
`truncated: true` and the text output ends with `Partial result: depth or
result limit reached.` When the deadline expires mid-walk, the command still
succeeds with the symbols gathered so far, `truncated: true` and
`deadline_exceeded: true`. Unresolved observations are never guessed into
edges.

The JSON report has `repo`, `indexed_at`, `symbol`, `direction`, `depth`,
`include_dispatch`, `nodes` (each a symbol with `distance`, `via` and, with
`--paths`, `path`), `truncated`, `deadline_exceeded` and `analysis`. The
`symbol` and every node carry `id` (the short form), `file`, `name`, `kind`,
`line` and `signature`, so callers and callees have the same shape in either
direction.

### tests

```text
trace-graph tests FILE:LINE[-LINE]... [--rev REF] [--depth N] [--json]
trace-graph tests --base REF [--rev REF] [--depth N] [--json]
```

Lists the tests that can reach some code, and why each one was selected. Name
the code by its lines, or use `--base` for everything that changed since a
commit.

For Go, the default analyzer resolves imports across [workspace
modules](languages.md#go). An inactive module can still have tests suggested
by local syntax. The JSON report omits the Go `package` field when the
directory is inactive or the import path is ambiguous. This keeps a test
result from a different copy of the module from matching by name.

```console
$ trace-graph tests internal/graph/changed_lines.go:47
Tests that can reach the changed code, from the index:

internal/graph/changed_lines.go:40  RevisionPair.changedLines  (5 callers)
  typed    internal/graph/changed_lines_test.go:10  TestChangedLines
           calls it
  typed    internal/graph/relevant_tests_test.go:101  TestRelevantGoTests
           reaches it through testsFor, then RevisionPair.TestsForChange
```

(Output shortened.)

| Flag | Default | Meaning |
| --- | --- | --- |
| `--base REF` | none | Find the tests for every declaration that changed between this commit and `--rev`. |
| `--rev REF` | the index; `HEAD` with `--base` | Read this commit instead of the index. |
| `--depth N` | `5` | How many calls away a test may be, 1–10. |
| `--json` | off | Protocol-1 report. |

**A listed test can reach the code. Whether it ran, and which lines it ran, is
not known here.** Only a test report says the first and a coverage report the
second. The Trace CLI compares this list with test reports; see `trace verify`.

With `--base` or `--rev` the answer comes from committed files. Nothing is
written, neither to the checkout nor to the index. Otherwise it comes from
the index, and a file that changed since it was indexed is refused, because
its line numbers would point at other code.

How it works:

1. The changed lines are matched with the declarations around them, in both
   versions of the file. Comment and layout changes and declarations that
   only moved are left out. A decorator or attribute belongs to its
   declaration.
2. Callers are followed up to `--depth` calls away, along the relationships
   the index holds. A chain is as good as its weakest link, and that is the
   `evidence` of the test at its end.
3. A Go constant or package variable is followed to the functions that use
   it. Code outside every declaration has no users: the test files that load
   it are listed instead, as whole files. They are listed for a constant or
   variable too, as a weaker answer than a test that uses it.
4. Go code that a package's `init` or `TestMain` leads to runs before every
   test of that package, so its test files are added as whole files. A test of
   another package that imports this one runs the `init` too, and is not
   listed.
5. Test files that import a declaration without a known call, and those named
   after its file, are added as whole files too.

| Evidence | What connects the test and the code |
| --- | --- |
| `typed` | calls resolved by the Go type checker |
| `scip` | references from an imported SCIP index |
| `import` | a call through an import statement to one declaration |
| `lexical` | a call of the only declaration the name can mean |
| `dynamic` | a possibility: an implementation an interface call may reach, or a function that something stores, returns or registers without running it |
| `naming` | only the names of the two files |
| `unknown` | only an equal name; listed when there is nothing better, at most five |

What counts as a test is described in
[languages](languages.md#tests). The JSON report has:

- `base_commit` and `head_commit`, or `indexed_at` and `freshness`;
- `changed`: each declaration with `changed_lines` (for lines that were only
  removed, the line before them), its `callers` outside tests, what it `uses`,
  its `tests` (`evidence`, `direct`, `distance`, `named`, `via` and `how` in
  words), `unknown_calls` of its name whose target is not known (calls on
  `self` or `this` are among them; calls on other expressions, such as
  `a.b.c()`, are not recorded outside Go), and `more`
  when callers beyond the depth were not followed. `call_targets` is `none`
  for a language whose calls are not read: an empty list says nothing there.
  `declaration_only` marks a type without code of its own, such as a Go struct
  or a TypeScript interface, which no test can run;
- `tests`: what a runner needs to find each one: `file`, `line`, `name`,
  `runner`, and `package`, `class` or `titles`. `scope` is `test`, `suite` or
  `file`;
- `removed` declarations; `changed_tests`, described like `tests`, with scope
  `helper` for other code of a test file; and `skipped` files with a reason
  (`unsupported_language`, `excluded`, `binary`, or `limit` for a source over
  8 MiB and for declarations beyond the limit below);
- `truncated`, when a declaration has more tests than are listed (50; see its
  `test_count`).

At most 400 changed declarations are answered for at once. The command has a
two-minute deadline.

### context

```text
trace-graph context [--path FILE] [--query WORDS] [--limit N] [--semantic]
```

Bounded, read-only protocol-1 JSON for agents and for the Trace CLI: symbols,
plus up to 50 relationships that start or end at those symbols. Both caps
are silent: the output has no `truncated` field, so an answer with exactly
`--limit` symbols or exactly 50 relationships may be incomplete.

| Flag | Default | Meaning |
| --- | --- | --- |
| `--query` | empty | Symbol words, searched as by `query`. Empty lists symbols in file and line order. |
| `--path` | empty | Restrict to one repository-relative file. Absolute paths and paths leaving the repository are rejected. Combines with `--query`. |
| `--limit` | `20` | Maximum symbols, 1–50. A value outside that range is replaced by 20. |
| `--semantic` | off | Rerank candidates by local embedding similarity. |

`status` is `ready`, `missing_index` (no database, or this repository is not
in it) or `needs_refresh` (a database without index state). `indexed_at` is
the index time in Unix milliseconds. A missing index is a normal JSON answer
with exit status 0, not an error. The command has a two-second deadline.

`--semantic` reranks a bounded candidate set: the 500 best search matches
plus up to 500 symbols in files whose path contains a query word, within
`--path` when given. Embeddings are local hashed word projections of a
symbol's split name, signature and file path. They are not a learned model,
and nothing is sent anywhere.
When the deadline ends the search early, the answer holds the best matches
found so far, possibly none, and `"truncated": true`.

### map

```text
trace-graph map [--tokens N] [--json]
```

Prints a compact repository map that fits a token budget (default 1024,
1–100000). Symbols are ranked by resolved call-graph importance (inbound
callers weigh three, outbound callees one), files by the summed importance
of their symbols, and lines are added until the next one would exceed the
budget. Text output is one `file:` header followed by `kind name` lines.

`--json` prints `protocol`, `repo`, `tokens` (the budget), `used_tokens`,
`files` (each with `file`, `symbols` and `score`), `symbols` (included),
`omitted_files`, `omitted_symbols`, `truncated` and `map` (the text).
`used_tokens` estimates four bytes per token, not a model tokenizer; the
budget is enforced against that estimate. An empty index produces an empty
map and `truncated: false`.

## Inspect

### inspect changes

```text
trace-graph inspect changes [--json]
```

Maps the hunks of `git diff HEAD` (staged and unstaged changes to tracked
files) to the indexed symbols whose line range they overlap. In a repository
without commits it uses the staged diff.

```console
$ trace-graph inspect changes
go.mod  lines 4-5
  (no symbols)
src/auth.ts  lines 13-13
  src/auth.ts:12  func  check
```

Symbols come from the index, so run `analyze` first if the edit added or
moved declarations. Untracked files are not part of the diff. The diff is
limited to 8 MiB and the command to ten seconds. `--json` prints `hunks` with
`file`, `old_start`, `old_lines`, `new_start`, `new_lines` and `symbols`.

### inspect trace-path

```text
trace-graph inspect trace-path <caller> <callee> [--json]
```

Shortest path from one symbol to another along resolved call edges:

```console
$ trace-graph inspect trace-path Execute versionCmd
Execute -> newRoot -> versionCmd
  internal/cli/root.go:116  func  Execute
  internal/cli/root.go:27  func  newRoot
  internal/cli/root.go:133  func  versionCmd
```

Fails with `no path between symbols` when there is none, and with
`symbol not found: <name>` or the ambiguity error for a bad selector.
Dispatch edges are not followed.

### inspect dead-code

```text
trace-graph inspect dead-code [--all] [--exclude GLOB] [--json]
```

Lists functions and methods that nothing in the index calls, dispatches to,
references as a value (callbacks, handlers, method values) or registers as a
route handler, skipping entry points and tests (`main`, `init`, names starting
with `Test`, `Benchmark`, `Example`, `Fuzz` or `test_`, and files whose path
contains `_test.`, `.test.`, `.spec.` or `/testdata/`), exported Go functions
of importable packages (outside `main` and `internal/`), cgo exports,
`//go:linkname` targets, and languages whose calls this build does not record.

Each result has a `confidence` (`high` when the index resolves every way the
symbol could be used, `low` otherwise — such as exported methods that may
satisfy external interfaces, methods that an interface of the same package
declares, a call or method value of the same name without a known target,
build variants, lexical-only languages, exported functions of a module whose
imports may be unresolved, or a skipped or partial Go type pass) and, for low confidence, a `reason`. Only
high-confidence results are listed unless `--all` is given; the count left out
is printed and reported as `low_confidence_omitted`. `--exclude` skips a file
by `path.Match` glob or directory prefix and may be repeated (invalid glob
syntax returns an error).

With a Tree-sitter build, call targets are unresolved so every candidate is
marked low confidence and omitted unless `--all` is given.

### inspect boundaries

```text
trace-graph inspect boundaries [--json]
```

Lists the namespaces of the index with their symbol counts, then every
resolved call that crosses from one namespace to another:

```console
$ trace-graph inspect boundaries
boundaries:
  cmd/trace-graph|main  (1 symbols)
  internal/cli|cli  (219 symbols)
  internal/store|store  (25 symbols)
cross-boundary calls:
  main -> Execute  [cmd/trace-graph|main -> internal/cli|cli]  cmd/trace-graph/main.go:11
```

A namespace is what the analyzer scopes names by. For Go it is the package,
written `<directory>|<package name>`. For TypeScript, JavaScript, Python,
Rust and Java it is a scope inside a file, written
`lex:<file>#<container>` with `#static` and `#export` markers. For
lexical-inventory languages and SCIP imports it is the file's directory, and
in a Tree-sitter build it is the file.

### inspect complexity

```text
trace-graph inspect complexity [--limit N] [--json]
```

Ranks functions and methods by a graph-only complexity heuristic. Each entry
has `callers` (distinct resolved inbound callers), `callees` (distinct
resolved outbound targets), `dispatch` (distinct dispatch targets) and
`score`, which is `1 + callees`. Results are ordered by score, then callers,
then file and line; `--limit` (default 50, 1–1000) caps the list and sets
`truncated`.

This is not cyclomatic complexity. The index stores relationships, not
branches, so the score is a lower bound and a ranking signal, not a verdict;
the JSON `metric` field says so. A Tree-sitter build resolves no call
targets, so every score is 1 there.

### cochange

```text
trace-graph cochange [--max-count N] [--max-pairs N] [--max-log-bytes N]
```

Lists pairs of files that changed in the same commits, most frequent first,
as `count  a  <->  b`. Pairs that changed together fewer than twice are
omitted, at most 20 pairs are printed, and `no co-change data` is printed
when there are none. Needs a Git checkout; it does not use the index.

| Flag | Default | Range | Meaning |
| --- | --- | --- | --- |
| `--max-count` | `200` | 1–1000 | Commits to scan. |
| `--max-pairs` | `100000` | 1–100000 | Unique file pairs; the command fails beyond this. |
| `--max-log-bytes` | `8388608` | 1024–67108864 | Bytes of `git log` output; the command fails beyond this. |

It pairs indexable sources and common configuration files (YAML, JSON, TOML,
INI, XML, Dockerfiles, Makefiles, Terraform, Gradle, Bazel), with the secret
and generated-state exclusions of indexing and the `.traceignore` of the Git
working-tree root. Lockfiles, Terraform variable files and the agent
configuration the Trace CLI never captures (`.mcp.json`,
`.claude/settings.local.json`, `.cursor/hooks.json`, `.gemini/settings.json`,
`.agents/hooks.json` at the working-tree root or at `--repo`) are left out.

When `--repo` is a subdirectory of the working tree, the result is limited to
that directory's history and paths, and its own `.traceignore` applies too.
As for `analyze --repo`, built-in exclusions apply to the path inside
`--repo`, so `cochange --repo vendor/lib` pairs that directory's files.

The log is read as a bounded NUL-delimited stream, so non-ASCII and
special-character paths are kept, and `diff.relative` is overridden, so a
configured relative diff cannot hide a subdirectory's history. From a commit
that touches very many files, only as many files are paired as fit the pair
budget: 447 with the default `--max-pairs`, never more than 500. The command
has a ten-second deadline.

### status

```text
trace-graph status [--json] [--timeout D]
```

Compares the working tree against the last committed index generation without
creating or migrating the database, reporting one of four states: `ready`
(matches the working tree), `stale` (changed, added or removed source files,
`tsconfig.json` changes, Go package directory changes, or an incomplete Go
type pass), `missing_index`, or `unknown` (check exceeded `--timeout`).

| Flag | Default | Meaning |
| --- | --- | --- |
| `--json` | off | Emit protocol-1 JSON (`repo`, `db`, `state`, and `freshness` with counts, up to 10 `paths`, `reason`, `indexed_at` and `checked_at`). |
| `--timeout D` | `10s` | Maximum time for the check (at most `1m`). |

### health

```text
trace-graph health
```

One JSON object describing the index:

| Field | Meaning |
| --- | --- |
| `indexed_at` | Time of the last committed generation, Unix milliseconds. |
| `files`, `symbols` | Indexed source files and symbols. |
| `calls`, `resolved_calls`, `unresolved_calls` | Call sites observed, and how many resolve to an indexed symbol. `unresolved_calls` is `calls` minus `resolved_calls`: every call site without a target, which is the `unresolved` and `dynamic` resolutions together. |
| `call_resolution` | Call sites by resolution: `typed`, `lexical`, `scip`, `dynamic`, `unresolved`. |
| `relations` | Relationships by kind: `call`, `import`, `route`, `implements`, `extends`, `dispatch`. |
| `files_with_warnings`, `file_warnings` | Count, and up to 20 entries, of files whose analysis was incomplete. |
| `go_types` | Record of the Go type pass: `status`, `packages`, `incomplete_packages`, `files`, `skipped_files`, `type_errors`, `typed_calls`, `dynamic_calls`, `implements`, `dispatch`, `dispatch_skipped`, `workspace` (true when a root `go.work` guides the pass), and `modules` (each discovered module directory and its path, empty for inactive or ambiguous modules). |
| `analysis` | The analyzer description that `capabilities` prints. |

A high `unresolved_calls` count is normal: calls into the standard library
and dependencies are never resolved. `type_errors` counts what the type
checker could not type without those packages; it does not mean the code
fails to compile. The command has a two-second deadline.

## Report

### report

```text
trace-graph report [--format md|html] [-o FILE] [--top N] [--json]
```

Architecture report: totals, symbols by kind, hotspot files, most-connected
symbols and up to 200 resolved call edges, with the count of call sites the
analyzer could not resolve.

| Flag | Default | Meaning |
| --- | --- | --- |
| `--format` | `md` | `md` (or `markdown`) or `html`. |
| `-o`, `--out` | see right | Markdown goes to stdout when omitted or `-`. HTML goes to `./graph-report.html` when omitted, to stdout with `-`. |
| `--top` | `15` | Hotspot files and symbols to list, 1–500. |
| `--json` | off | Print the report data as JSON. When a file is written, the JSON has `format`, `path` and `report`. |

See [inspection and reports](inspect-and-reports.md#report).

### viz

```text
trace-graph viz [--format html|mermaid|dot] [--limit N] [-o FILE]
```

Exports files, symbols and resolved calls. `html` (the default) writes a
self-contained interactive explorer; `mermaid` and `dot` print a text
diagram, or write it with `-o`. `-o`, `--output`, `--out` and `--file` all
name the output file; HTML defaults to `./graph.html`, text diagrams to
stdout. `--limit` (default 200, 1–1000) caps diagram nodes; at most four
edges per node are kept. See
[inspection and reports](inspect-and-reports.md#viz).

## Compare

These three commands are described in depth in
[comparing revisions](comparing-revisions.md).

### snapshot

```text
trace-graph snapshot [--limit N] > snapshot.ndjson
```

Streams a versioned `trace.graph/v1` NDJSON export of the index from one read
transaction: a `metadata` record, `symbol` records, `relation` records and a
final `complete` record. `--limit` (default `100000`, 1–1000000) bounds the
symbol and relationship records; a capped export ends with
`"truncated": true`.

### changes

```text
trace-graph changes --base snapshot.ndjson
```

Compares a complete snapshot with the current index and prints JSON with a
`changes` array. `--base` is required. The snapshot must come from the same
repository path and the same analyzer.

### compare

```text
trace-graph compare --base REF [--head REF] [flags]
```

Compares the symbols of two local Git commits without changing the checkout,
the Git index, refs or the stored code map.

| Flag | Default | Meaning |
| --- | --- | --- |
| `--base REF` | required | Base commit reference, resolved once. |
| `--head REF` | `HEAD` | Head commit reference, resolved once. |
| `--detect-renames` | off | Pair unique exact-content relocated files with the same extension, and renamed symbols by name-normalized body evidence. |
| `--detect-edited-renames` | off | Also pair moved source files with sufficient shared content and a unique mutual match. |
| `--review-evidence` | off | Emit bounded symbol, caller-path and resolution evidence for a committed review. |
| `--review-file FILE` | none | With `--review-evidence`: limit changed symbols to this exact file. Repeatable. |
| `--review-policy-rev REF` | none | With `--review-evidence`: also apply the committed `.traceignore` from this revision. |

## Agents

### mcp

```text
trace-graph --repo /path/to/repo mcp [--auto-refresh]
```

Serves the code map of `--repo` to an MCP client over stdin/stdout. Read-only
lookup tools: `graph_search`, `graph_def`, `graph_neighbors`, `graph_impact`,
`graph_tests`, `graph_context`, `graph_cochange`, `graph_dead_code`, `graph_boundaries`,
`graph_complexity`, `graph_diagram`, `graph_query` and `graph_map`. Every tool
result carries `freshness`; `graph_refresh` updates or creates the index
incrementally (1–60s budget), and `--auto-refresh` refreshes a stale or
missing index automatically before answering lookups. See
[MCP server](mcp.md).

### agent-guide

```text
trace-graph agent-guide [--format text|claude|cursor|agents] [--strict] [--write FILE] [--dry-run] [--force-overwrite]
```

Prints instructions that tell a coding agent how to use the code map.

| Flag | Default | Meaning |
| --- | --- | --- |
| `--format` | `text` | `text`, `claude` (for `CLAUDE.md`), `cursor` (for `.cursorrules`) or `agents` (for `AGENTS.md`). |
| `--strict` | off | Append mandatory tool-use rules. |
| `--write FILE` | none | Create or update the managed `<!-- trace-graph:begin -->` / `<!-- trace-graph:end -->` block in FILE, keeping user content outside the block. |
| `--dry-run` | off | With `--write`, print the planned change as a unified diff without modifying FILE. |
| `--force-overwrite` | off | With `--write`, replace the entire file with only the managed trace-graph block. |

See [agents](agents.md).

## Other

### capabilities

```text
trace-graph capabilities [--json]
```

JSON description of the analyzer compiled into this executable: `version`,
`analyzer` (`inventory-v22` or `treesitter-v11`), `analyzer_versions`,
`languages`, `relationships` and at most eight `limitations`. The output is
JSON with or without `--json`.

### version

```text
trace-graph version [--json]
```

Prints `trace-graph <version>`. The version is set by the coordinated Trace
bundle build; a plain `go build` reports `dev`. With `--json`, prints
protocol-1 JSON with `version`, `commit`, `modified`, `go`, `platform`,
`analyzer`, and per-language analysis depth (`languages`).

### completion

```text
trace-graph completion bash|zsh|fish|powershell
```

Prints a shell completion script.
