# Changelog

All notable changes to `trace-graph` are documented in this file.

The format is based on
[Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this project
follows [Semantic Versioning](https://semver.org/spec/v2.0.0.html).
`trace-graph` is versioned together with the coordinated Trace bundle
(`trace`, `trace-brain`, `trace-graph`), so its version always equals the
bundle's.

## [Unreleased]

### Added

- **Watch mode.** `analyze --watch` keeps the index current without the Trace
  daemon: it polls the working tree (`--interval`, default 1s), waits for a
  burst of edits to stay quiet (`--debounce`, default 500ms), re-indexes
  incrementally and stops cleanly on Ctrl-C or SIGTERM.
- **Structured lookups.** `def --json` and `neighbors --json` print the same
  protocol-1 envelope as `query`, with symbols carrying `id` (short form),
  `file`, `name`, `kind`, `line` and `signature`; `neighbors` callers carry
  both the caller's declaration and the call site. `impact --json` already
  reported its symbol and nodes in that shape.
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
- **Dead-code exclusions.** `inspect dead-code --exclude GLOB` skips files
  by glob or directory prefix.

## [0.0.1] - Unreleased

Not yet released. This section describes what 0.0.1 contains and will get
its date when the bundle is published. Earlier builds were distributed
without a changelog.

### Added

- **Code map.** `analyze` and `refresh` index files, symbols and
  relationships (`call`, `import`, `route`, `implements`, `extends`,
  `dispatch`) into a local SQLite database, with every relationship labelled
  by how it was resolved (`typed`, `lexical`, `scip`, `module`, `dynamic`,
  `unresolved`).
- **Analyzers.** A pure-Go default analyzer (`inventory-v16`) for 34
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

[Unreleased]: https://github.com/UseTrace-SI/trace-graph/commits/main
