# Contributing to trace-graph

Thanks for helping. This page lists what you need to build, test and submit
a change. The commands are the ones CI runs
([`.github/workflows/ci.yml`](.github/workflows/ci.yml)).

## Setup

- Go 1.26 or newer. The module's `toolchain` line selects Go 1.27.5, which is
  what CI uses; the `go` command downloads it when your local Go is older.
- `git`.
- A C compiler, only for the Tree-sitter build and its tests.

```sh
git clone https://github.com/UseTrace-SI/trace-graph.git
cd trace-graph
go build -o bin/trace-graph ./cmd/trace-graph
./bin/trace-graph version
```

`bin/`, `.trace-graph/` and `*.db` are ignored by Git.

## Layout

| Path | Contents |
| --- | --- |
| `cmd/trace-graph` | the `main` package |
| `internal/cli` | commands, output formats and the MCP server |
| `internal/graph` | analyzers, indexing pipeline, resolution, revision comparison, SCIP import |
| `internal/store` | SQLite schema, migrations and search |
| `internal/embed` | local hashed embeddings for `context --semantic` |
| `internal/ident` | identifier splitting for search |
| `docs/` | user documentation |

Files ending in `_default.go` belong to the default analyzer
(`//go:build !treesitter`) and files ending in `_treesitter.go` to the
Tree-sitter build. A change to shared behaviour usually needs both.

## Checks

Run these before opening a pull request. They are the CI steps, in order.

```sh
# Dependency vulnerability scan
go install golang.org/x/vuln/cmd/govulncheck@v1.9.0
govulncheck ./...

# Pure Go build, vet, lint
CGO_ENABLED=0 go build ./...
go vet ./...
GOTOOLCHAIN=local go install honnef.co/go/tools/cmd/staticcheck@v0.8.2
staticcheck ./...

# Tests. The run without the race detector is the one that enforces
# wall-clock budgets.
go test -count=1 -timeout=5m ./...
go test -race -count=1 -timeout=5m ./...

# Tree-sitter build (needs a C compiler)
go vet -tags treesitter ./...
go test -tags treesitter -count=1 -timeout=5m ./...
go test -race -tags treesitter -count=1 -timeout=5m ./...
```

CI also repeats the regression cases 100 times under the race detector, for
both builds:

```sh
go test -race -count=100 -run 'TestRegression|TestCompanion|TestCommitComparison|TestRevision' -timeout=30m ./...
go test -race -tags treesitter -count=100 -run 'TestRegression|TestCompanion|TestCommitComparison|TestRevision' -timeout=30m ./...
```

and cross-compiles the default build for the other release targets and for
Windows:

```sh
for target in windows/amd64 windows/arm64 darwin/amd64 darwin/arm64 linux/arm64; do
  GOOS=${target%/*} GOARCH=${target#*/} CGO_ENABLED=0 go build ./... &&
  GOOS=${target%/*} GOARCH=${target#*/} CGO_ENABLED=0 go vet ./... || break
done
```

Notes:

- Some tests assert wall-clock budgets. On a busy machine, rerun a failing
  package alone (`go test -p 1 -count=1 ./internal/graph`) before treating a
  timing failure as real.
- `go install` puts tools in `$(go env GOPATH)/bin`; set `GOBIN` to install
  them somewhere else.
- Format with `gofmt`.

## Guidelines

- **Never guess an edge.** A relationship gets a target only when the
  evidence is unambiguous; otherwise it stays `unresolved` or `dynamic`.
  A change that resolves more calls needs tests for what it must *not*
  resolve.
- **Stay bounded.** Commands have deadlines and output limits, and inputs
  (files, Git output, snapshots, SCIP indexes) have size limits. New code
  that reads input needs a limit and a test for it.
- **Keep the default build pure Go.** It must build with `CGO_ENABLED=0`.
  cgo belongs behind the `treesitter` build tag.
- **Bump the analyzer version** (`analyzerVersion` in
  `internal/graph/analyze_default.go` or `analyze_treesitter.go`) when a
  change alters what an unchanged file produces, so existing indexes are
  re-analyzed.
- **Schema changes** need a migration in `internal/store` that preserves the
  indexed generation where possible, and a test that upgrades an old
  database.
- **Add a regression test** with every bug fix.
- **Update the docs.** Every command, flag, limit and error message in
  `README.md` and `docs/` is meant to match the binary. If you change one,
  change the other. `TestREADMEGitVersionMatchesRevisionCode` in
  `internal/graph` reads `README.md` and requires it to mention the
  `GIT_NO_LAZY_FETCH` fallback.
- Add an entry to [CHANGELOG.md](CHANGELOG.md) under `Unreleased` for a
  user-visible change.

## Commits and pull requests

- Use short imperative subjects with a conventional prefix: `feat:`, `fix:`,
  `docs:`, `test:`, `ci:`, `build:`.
- Turn on the Git hooks once per clone with `git config core.hooksPath .githooks`.
  They check formatting and private keys before a commit, and lint before a
  push. AI tools are not credited as co-authors: the hooks remove such lines
  and CI refuses them.
- Keep a pull request to one topic, and say what you ran.
- Do not commit binaries, databases or generated reports.

## Reporting bugs

Open an issue with the output of `trace-graph version` and
`trace-graph capabilities`, the command you ran, what you expected and what
happened. A small repository that reproduces the problem helps most.

Report security problems privately, as described in
[SECURITY.md](SECURITY.md).

## Licence

By contributing you agree that your contributions are licensed under the
[Apache License 2.0](LICENSE).
