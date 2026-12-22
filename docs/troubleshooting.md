# Troubleshooting

Errors are printed on stderr as `Error: <message>`, usually followed by the
command's usage text. The usage text does not mean the flags were wrong; read
the first line.

## Index

### `read index (run trace-graph refresh first): stat .../graph.db: no such file or directory`

No index exists at the database path. Lookups never create one. Run
`trace-graph analyze` in the repository, and check that `--repo` and `--db`
are the ones used when indexing. Through MCP the same text arrives as a tool
error.

### `index unavailable; run trace-graph refresh`

The database exists but holds no index for this repository path. Typical
causes: the directory was moved or renamed (the index is keyed by the
canonical absolute path), the index was written through a different `--repo`,
or a shared `--db` has not been indexed for this repository yet. Run
`trace-graph analyze`.

`context` reports the same situations as JSON, with `"status":
"missing_index"` or `"needs_refresh"` and exit status 0.

### Searches return nothing

`query`, `def` and `symbols` print nothing and exit 0 when there is no match.
Check, in order:

1. `trace-graph health` shows a non-zero `symbols` count for this
   repository.
2. The file is indexed: it has a [supported extension](languages.md), is not
   ignored by Git, is not under `node_modules/`, `vendor/` or another
   [excluded path](indexing.md#what-is-indexed), and is not in
   `.traceignore`.
3. The declaration form is one the analyzer recognizes. Lexical-inventory
   languages find only keyword-introduced declarations.
4. The index is current. Run `trace-graph analyze` after adding code.

### `index in progress in another process (or analysis deadline exceeded); retry after it completes`

Another `analyze` or `refresh` holds the database writer, or this run could
not finish inside the one-minute indexing deadline. If the Trace daemon is
running it may be refreshing the same index; retry shortly. The previous
generation is still intact and readable.

### Indexing fails on a large repository

Indexing stops at one minute, 100,000 files or 512 MiB of source, and keeps
the previous generation. A single file over 8 MiB does not stop it: the file
is skipped with a warning. There is no flag to raise these limits. Options:

- Exclude generated and vendored code with `.traceignore`.
- Index a subdirectory: `trace-graph --repo services/api analyze`. Each
  `--repo` is its own index.
- Retry on a quieter machine if the cause is the deadline; a 30 MB Go tree
  indexed in 26 to 36 seconds on a moderately loaded 16-thread machine and in
  50 to 56 seconds on a heavily loaded one (see
  [performance](indexing.md#performance)).

### `.traceignore supports relative paths, directory prefixes and single-level globs; ! and ** are unsupported`

The `.traceignore` at the repository root uses negation or `**`. Rewrite the
pattern; see [`.traceignore`](indexing.md#traceignore).

### `warning: <file>: ...` during `analyze`

A file's analysis was incomplete: most often two same-named declarations on
one line in minified code, or a file over 8 MiB, which is skipped. The rest of the index is fine. `health` lists up
to 20 such files. Excluding the file with `.traceignore` silences it.

## Lookups

### `ambiguous symbol; use the symbol ID from context`

Several symbols share the name. Get the IDs and pass one:

```sh
trace-graph query Execute --json     # each symbol has an "id"
trace-graph impact internal/cli/root.go:Execute:116
```

### `symbol not found`

`impact` and `inspect trace-path` match exact names. Use `query` to find the
spelling, then pass the name or ID.

### No callers, or fewer than expected

`neighbors` and `impact` list only calls resolved to an indexed symbol.
Reasons a real call is missing:

- The binary is a Tree-sitter build, which resolves no calls
  (`trace-graph capabilities` shows `treesitter-v10`).
- The language has lexical inventory only (no calls).
- The call goes through an interface. Try `impact --include-dispatch`.
- The call is made through a dynamic function value, reflection, on
  `this`/`self`, or from code behind another build tag or operating system
  (Go calls inside closures are attributed to the enclosing function).
- The caller was added after the last `analyze` (check `trace-graph status`).

`trace-graph health` shows the totals by resolution.

### `context deadline exceeded`

A lookup hit its fixed deadline: two seconds for `health`, `context` and the
MCP tools, ten for `snapshot`, `inspect`, `report`, `viz` and `cochange`.
`impact` returns a partial result instead. This happens when a very large
index meets a busy machine: on a 476 MB index of 53,763 symbols and 228,160
call sites, `health` took 1.1 to 2.0 seconds under moderate load and failed
this way under heavy load (see [performance](indexing.md#performance)).
Retry, narrow the query with `--path` or a smaller `--limit`, or index a
subdirectory.

### `inspect dead-code` lists code that is in use

It lists functions and methods with no resolved `call`, `dispatch`,
`reference`, or `route` edge targeting them, split into `high` and `low`
confidence (`--all` shows low-confidence results; `--exclude GLOB` skips
matching files or directories). Reflection, cross-module interfaces, and
framework hooks outside the index can still call listed functions. See
[inspection](inspect-and-reports.md#inspect-dead-code).

## Git

### `local Git comparison command failed ... not a git repository`

`compare` and `cochange` need a Git working tree, and `compare` needs
`--repo` to be its root. `analyze` and the lookups work without Git.

### `inspect changes` fails with `exit status 129`

The directory is not a Git checkout. `inspect changes` reads `git diff`.

### `compare` fails on a missing object

Comparisons use local objects only and never fetch. In a shallow or partial
clone, fetch the commits first (`git fetch --unshallow`, or fetch the base
branch), then compare again. Git 2.45 and newer is run with
`--no-lazy-fetch`; older releases get the `GIT_NO_LAZY_FETCH` environment
fallback.

### `snapshot analyzer differs; compare snapshots produced by the same parser build`

The snapshot was written by the other analyzer (default vs Tree-sitter) or
another analyzer version. Take a new snapshot with the current binary.

## Installation

### `trace-graph: command not found`

The installer puts binaries in `~/.local/bin` and does not edit shell
profiles. Add it to your `PATH`:

```sh
export PATH="$HOME/.local/bin:$PATH"
```

### `trace-graph version` prints `dev`

The binary was built with plain `go build`. That is expected for a build from
a clone; see [installation](install.md#building-from-a-clone) for stamping a
version.

### `build constraints exclude all Go files`

A `-tags treesitter` build was attempted with cgo disabled or without a C
compiler. Install one and build with `CGO_ENABLED=1`, or drop the tag.

### The Trace CLI does not pick up the code map

`trace-graph` must be on the `PATH` of the Trace *daemon*, not only of your
shell. Restart the daemon after installing, then check
`trace companions status`.

### An MCP client shows no tools or an error on start

Run the configured command by hand: `trace-graph --repo /path/to/repo mcp`
should start and wait for input (stop it with Ctrl-D). If it is not found,
use an absolute path in the client configuration. Then make sure the index
exists: `trace-graph --repo /path/to/repo health`.

## Starting over

The index is derived data. To rebuild from nothing:

```sh
rm -rf .trace-graph          # or .trace/graph in a Trace project
trace-graph analyze
```
