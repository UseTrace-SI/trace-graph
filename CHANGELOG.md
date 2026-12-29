# Changelog

All notable changes to `trace-graph` are documented in this file.

The format is based on
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project
follows [Semantic Versioning](https://semver.org/spec/v2.0.0.html).
`trace-graph` is versioned together with the coordinated Trace bundle
(`trace`, `trace-brain`, `trace-graph`), so its version always equals the
bundle's.

## [Unreleased] - next: 0.0.4

### Added

- **JavaScript module exports and parameters.** The default analyzer
  can follow a unique name through several wildcard exports when every
  source has a known export list. It checks constants for ambiguity,
  refreshes unchanged callers, and uses the committed files for revision
  comparisons. It recognizes flat destructured parameter defaults,
  assignments to parameters and nested helpers after simple returns.

- **Local JavaScript helpers and generated modules.** The default analyzer
  resolves a unique nested function inside its declaring block. It now
  distinguishes local initializers and TypeScript type defaults from
  writes that change an outer binding. Both
  builds can follow explicit relative TypeScript paths to JavaScript
  implementations when a higher-priority source or declaration is absent.
  Excluded paths stop the lookup. The next analysis rebuilds cached
  indexes with `inventory-v25` or `treesitter-v12`.

- **JavaScript and TypeScript calls.** The default analyzer finds calls in
  template expressions, parameter defaults, spreads and functions with
  inline object return types. Loop iterables retain their original bindings.
  Unique nested function declarations can resolve within their scope.
  Namespace forwards and files containing a single export-star statement
  preserve named exports. The analyzer version change rebuilds existing
  indexes on the next analysis.

- **JavaScript and TypeScript exports.** The default analyzer follows
  explicit local aliases, named defaults and imported names exported again
  through a local list. Type-only imports can still explain a type
  relationship without creating a runtime call. Refreshing an exporter
  updates links from unchanged files.

- **Go workspaces.** The default analyzer uses the root `go.work` to choose
  local modules for call targets and relevant tests. Review evidence and
  `tests --base` now check nested modules in each commit, including when
  there is no workspace. Switching between two copies in `go.work` updates
  the affected links on refresh.

- **Relevant tests.** `trace-graph tests` and the MCP tool `graph_tests` list
  the tests that can reach given lines, or everything that changed since a
  commit, and say what connects each one: calls resolved by types, a SCIP
  index or an import, a possible implementation of an interface, a file name,
  or only an equal name. Go, Python, JavaScript and TypeScript tests are
  recognized. A listed test can reach the code; it has not been run.
- **Uses of Go variables and constants.** The type pass records which
  declarations use a package-level variable or constant, so a changed limit
  leads to the functions and tests that depend on it.

### Changed

- **Analyzers `inventory-v21` and `treesitter-v11`.** JavaScript and TypeScript tests are recognized
  as globals (Jest, Mocha), with `.each` tables, options and more runners, and
  Go calls inside a function that is only stored, returned or registered are
  marked as such. The default analyzer also handles workspace imports.
  The fixes below change what is stored too. The first refresh
  analyzes every file again.
- **`context` lists calls first.** Of the 50 relationships it returns, the
  references now come last.
- **Larger comparisons.** `compare`, and with it the pull request check of the
  Trace CLI, stopped at 100,000 observations for each side. That is less than
  the Trace CLI's own repository has. The limit is 500,000 now.

### Fixed

- **`context --semantic` out of time.** A search that reached its two-second
  limit looked like one without matches. The answer now has `truncated: true`.
- **`inspect dead-code` is certain less often, and right more often.** It gave
  high confidence to methods that only an interface or a type constraint of
  their package requires, to methods used through a value whose type comes
  from a dependency, and to any Go code when the type pass was skipped because
  the repository has more than 32 MiB of it. These have low confidence now.
- **Go files with a syntax error.** Such a file gives no calls, so functions
  used only there were listed as certainly dead while it was being edited. What
  it names has low confidence now.
- **Nested Go modules.** Packages of a module below the repository root, or in
  a repository without a root `go.mod`, import each other by that module's
  path. Such calls resolve now; before, the functions they call were listed as
  dead code.
- **Python imports of other modules.** `import logging` led to a file such as
  `app/logging.py` when it was the only one of that name. An absolute import
  resolves only from a directory it can be read from.
- **Calls on `self` and `this`** in Python, JavaScript, TypeScript and Java were
  dropped, so `tests` reported no unknown calls for the methods they may
  reach. They are stored without a target now.
- **Tests that `tests` missed.** A Go test with an unnamed `*testing.T`
  parameter was not recognized, and code that runs through a package's `init`
  or `TestMain` was not connected to its tests.
- **`tests --base` with a source over 8 MiB** failed. The file is left out, as
  in the index, and listed under `skipped` when it changed.
- **`graph_tests` could exceed 64 KiB** for a range with many declarations.

## [0.0.3] - 2026-12-22

Part of the coordinated 0.0.3 bundle.

### Fixed

- **One oversized file no longer stops indexing.** A source over 8 MiB (such
  as a generated bundle) made every `analyze` and `refresh` fail. It is now
  left out with a file warning while the rest of the repository is indexed,
  and is picked up again once it is small enough.

## [0.0.2] - 2026-12-15

Part of the coordinated 0.0.2 bundle.

### Added

- **Index status & freshness.** `trace-graph status [--json] [--timeout D]`
  reports whether the index matches the working tree (`ready`, `stale`,
  `missing_index`, or `unknown`), including changed/added/removed counts,
  TypeScript config changes, Go package directory changes, and incomplete Go
  type passes.
- **MCP freshness & on-demand refresh.** Every MCP tool result now carries a
  `freshness` summary, `graph_refresh` updates or creates the index
  incrementally within a bounded budget (1–60s), and `mcp --auto-refresh`
  automatically refreshes a stale or missing index before lookups. MCP server
  instructions also include untrusted-data framing for repository symbols,
  signatures, file paths, and comments.
- **Watch mode.** `analyze --watch` keeps the index current without the Trace
  daemon: it polls the working tree (`--interval`, default 1s), waits for a
  burst of edits to stay quiet (`--debounce`, default 500ms, or immediate with
  `0s`), re-indexes incrementally (including when index state goes missing) and
  stops cleanly on Ctrl-C or SIGTERM.
- **Structured lookups & `end_line`.** `def --json` and `neighbors --json`
  print the same protocol-1 envelope as `query`, and symbol JSON responses now
  include `end_line` (when available) alongside `id` (short form), `file`,
  `name`, `kind`, `line`, and `signature`; `neighbors` callers carry both the
  caller's declaration and the call site.
- **MCP graph surface.** Six read-only tools join the MCP server:
  `graph_dead_code` (confidence, reasons and file exclusions),
  `graph_boundaries`, `graph_complexity` (a graph-only heuristic),
  `graph_diagram` (Mermaid or DOT), `graph_query` (filtered ad hoc query)
  and `graph_map` (token-budgeted repository map).
- **Ad hoc query.** `query --where FILTER` narrows symbol search with
  read-only `field<op>value` filters over `file`, `name`, `kind` and `line`,
  with a clause cap, bound parameters and a row limit.
- **Complexity ranking.** `inspect complexity` ranks functions and methods
  by distinct resolved callees, with inbound callers and dispatch targets.
- **Diagram export.** `viz --format mermaid|dot` exports the graph as text.
- **Repository map.** `map --tokens N` prints a ranked repository map that
  fits a token budget and reports omitted files and symbols.
- **Dead-code precision & exclusions.** `inspect dead-code` now reports only
  functions and methods, accounts for Go closure calls, package-level
  initializers, function/method values, route handlers, and exported package
  API, attaches `high`/`low` confidence with reasons (`--all` lists
  low-confidence results), and supports `--exclude GLOB`.
- **Managed `agent-guide` blocks.** `agent-guide --write FILE` updates a
  delimited `<!-- trace-graph:begin -->` / `<!-- trace-graph:end -->` block in
  place instead of replacing the file, with `--dry-run` unified diffs and
  `--force-overwrite`.
- **Build metadata & language depth.** `version --json` reports build version,
  VCS commit/dirty status, Go version, platform, active analyzer, and
  per-language analysis depth.
- **Repository root discovery & `$TRACE_GRAPH_DB`.** Running without `--repo`
  from a subdirectory discovers the Git working-tree root so one checkout
  shares a single index; `$TRACE_GRAPH_DB` overrides the default index path
  when `--db` is omitted; indexes created inside a Git checkout are excluded
  locally via `.git/info/exclude`.
- **Windows preview & CI.** Published preview Windows zip bundles
  (`windows/amd64`, `windows/arm64`) and enabled the full package test suite
  and CLI smoke tests on `windows-latest` in CI.

### Changed & Fixed

- **Analyzer `inventory-v18`.** Bumped the default analyzer version from
  `inventory-v17` to `inventory-v18` for Go closure and initializer call
  attribution, Go raw-string masking, Clojure `defn-`, `go.mod` inline
  comments, O(N) `maskSpans` token scanning, and Git merge-conflict path
  deduplication.
- **Concurrency & performance.** Enabled a WAL reader connection pool for
  file-backed SQLite databases, shared a pooled read-only `*sql.DB` across
  MCP server tool calls, and replaced linear MCP truncation with binary
  search (plus JSON-escaped size trimming for `graph_diagram` and `graph_map`).
- **Security & reliability hardening.** Confined `.git/info/exclude` writes
  via `os.OpenRoot` with symlink and untrusted-`gitdir` rejection; added
  `--no-textconv` and hunk-body tracking to `inspect changes`; hardened MCP
  stdio transport against malformed frames and handler panics; made SCIP
  imports atomically replace per-repo data with `func` kind consistency,
  dangling-target guards, and Windows drive-path rejection; upgraded toolchain
  to Go 1.27.5 (`GO-2026-7052`, `GO-2026-7051`, `GO-2026-7049`, `GO-2026-7038`).

## [0.0.1] - 2026-12-09

First public release in the coordinated 0.0.1 bundle. Earlier builds were
distributed without a changelog.

### Added

- **Code map.** `analyze` and `refresh` index files, symbols and
  relationships (`call`, `import`, `route`, `implements`, `extends`,
  `dispatch`) into a local SQLite database, with every relationship labelled
  by how it was resolved (`typed`, `lexical`, `scip`, `module`, `dynamic`,
  `unresolved`).
- **Analyzers.** A pure-Go default analyzer (`inventory-v17`) for 34
  languages: package-wide `go/types` checking for Go; declaration-aware
  lexical analysis for TypeScript, JavaScript, Python, Rust and Java,
  including `tsconfig.json` path aliases and HTTP routes; line-level
  inventory for the rest. An optional Tree-sitter analyzer
  (`treesitter-v10`, `-tags treesitter`, needs cgo) for Go, Python,
  JavaScript, TypeScript, Rust, Java, C, C++ and Ruby.
- **Incremental indexing.** Unchanged files are skipped by stat key and
  content hash, changed files are parsed by a bounded worker pool, and each
  generation is committed in one transaction that leaves the previous one
  intact on failure.
- **Lookups.** `query` and `symbols` (ranked search over split identifier
  words, `--limit`, `--json`), `def`, `neighbors`, `impact` (transitive
  callers or callees with `--depth`, `--paths`, `--include-dispatch`),
  `context` (bounded protocol-1 JSON, optional `--semantic` reranking with
  local embeddings) and `health`.
- **MCP server.** `trace-graph mcp` serves six read-only, bounded tools over
  stdio: `graph_search`, `graph_def`, `graph_neighbors`, `graph_impact`,
  `graph_context` and `graph_cochange`.
- **Inspection.** `inspect changes`, `inspect trace-path`,
  `inspect dead-code`, `inspect boundaries` and `cochange`.
- **Reports.** `report` in Markdown or as a self-contained offline HTML page,
  and `viz`, a self-contained interactive graph explorer.
- **Revision comparison.** `snapshot` (versioned `trace.graph/v1` NDJSON),
  `changes` against a snapshot, and `compare` between two local Git commits
  from Git objects in memory, with exact and edited file-rename detection,
  symbol-rename detection and bounded review evidence.
- **SCIP import.** `import-scip` loads symbols, references and
  implementations from a binary SCIP index with a pure-Go decoder.
- **Agent instructions.** `agent-guide` in `text`, `claude`, `cursor` and
  `agents` formats, with `--strict` and `--write`.
- **Trace integration.** Protocol-1 `refresh` and `context` for the Trace
  CLI, `capabilities`, and the `.trace/graph/graph.db` location in Trace
  projects.
- **Safety.** Built-in exclusion of secret paths, dependency trees and
  generated state; `.traceignore`; Git commands isolated from ambient
  `GIT_*` variables with lazy fetches disabled; source reads anchored to the
  repository root.
- **Documentation.** A rewritten README, reference documentation under
  `docs/`, this changelog, a contributing guide and a security policy.
- **CI.** Tests on Linux and macOS for both analyzers, `govulncheck`,
  `staticcheck`, and a cross-compile check for `windows/amd64`,
  `windows/arm64`, `darwin/amd64`, `darwin/arm64` and `linux/arm64`.

### Known limitations

- Indexing has a fixed one-minute deadline; very large repositories do not
  fit and keep their previous index.
- There are no Windows bundles or installer, and the test suite does not run
  on Windows.
- Data loaded with `import-scip` does not survive a later `analyze` of the
  same database; keep it in a separate `--db`.
- `health` can exceed its two-second deadline on a very large index when the
  machine is heavily loaded.

[0.0.2]: https://github.com/UseTrace-SI/trace-graph/compare/v0.0.1...v0.0.2
[0.0.1]: https://github.com/UseTrace-SI/trace-graph/releases/tag/v0.0.1
