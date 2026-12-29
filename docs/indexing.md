# Indexing

`trace-graph analyze` (or `refresh`, the same run with JSON output) reads the
current checkout and writes one index generation to a local SQLite database.
This page describes what goes into the index, how a refresh stays incremental,
what protects the index, and the limits.

## Where the index lives

| Situation | Index path |
| --- | --- |
| `--db FILE` | `FILE` |
| `$TRACE_GRAPH_DB` (when `--db` is omitted) | `$TRACE_GRAPH_DB` |
| Default | `<repo>/.trace-graph/graph.db` |
| Trace project: `<repo>/.trace/trace.db` exists and `<repo>/.trace-graph/graph.db` does not | `<repo>/.trace/graph/graph.db` |

When `--repo` is omitted inside a Git checkout, `trace-graph` walks upward to
the Git working-tree root, so commands run from subdirectories share one index.
An explicit `--repo DIR` is used as given and may select a subdirectory.
Default paths are anchored to the resolved repository root, not to the current
directory. A pre-existing `.trace-graph/graph.db` keeps taking precedence in a
Trace project, so earlier data is not orphaned.

The directory is created with mode `0700`. SQLite runs in WAL mode, so
`graph.db-wal` and `graph.db-shm` files appear next to the database.
`trace-graph` does not edit `.gitignore`; instead, when an index is created
inside a Git working tree and not already ignored by Git, it adds a local
pattern to the repository's `.git/info/exclude` file (the whole `.trace-graph/`
or `.trace/graph/` directory, or a custom DB file and its `-*` sidecars).
Exclude writes are best-effort, confined via `os.OpenRoot` to a verified
regular `.git` directory or linked worktree/submodule gitdir whose back-pointer
matches the checkout, refuse symlinks at `.git`, `info`, or `exclude`, and
serialize updates to avoid duplicate lines. The index directory is never
indexed either way.

The index is derived data. It stores file paths, symbol names, kinds, lines,
signatures (declaration lines), relationships, content hashes and local
embedding vectors, not whole source files. Delete it at any time; `analyze`
rebuilds it.

Symbol IDs and cache keys include the canonical repository path (absolute,
symbolic links resolved). If a repository directory is moved or renamed, the
index it carries no longer answers for the new path: `context` reports
`missing_index` and searches come back empty until `analyze` runs again. One
database can hold several repositories.

## What is indexed

In a Git checkout: tracked files and untracked files that Git does not
ignore, with an [indexed extension](languages.md#support-matrix).

In a directory that is not a Git checkout: every file with an indexed
extension. Without a `.gitignore`, such a directory additionally skips
`.venv/` directories and `*.min.js` bundles anywhere, and `dist/`, `build/`
and `target/` directories that sit beside a build manifest (`package.json`,
`Cargo.toml`, `pyproject.toml`, `setup.py`, `setup.cfg`, `pom.xml`,
`build.gradle`, `build.gradle.kts`), at the root or deeper. Directories with
those names elsewhere, such as `go/build` or `cmd/dist`, are indexed.

Always excluded, even when tracked:

- **Generated state**: `.git/`, `.trace/`, `.trace-brain/` and
  `.trace-graph/` directories.
- **Dependency trees**: `node_modules/` and `vendor/` directories at any
  depth, Yarn Plug'n'Play loaders
  and data (`.pnp.cjs`, `.pnp.loader.mjs`, `.pnp.js`, `.pnp.data.json`) and
  Yarn releases in `.yarn/releases/`.
- **Secret paths**, following the Trace CLI's built-in list: `.aws/` and
  `.ssh/` directories; `.env*`, `*.pem`, `*.key` and default SSH key names in
  any path element; and by file name `credentials.json`,
  `service-account*.json`, `kubeconfig`, `kubeconfig.yaml`, `kubeconfig.yml`,
  `*.kubeconfig`, `.npmrc`, `.pypirc`, `.netrc`, `.git-credentials`,
  `.pgpass`, `*.tfstate`, `*.tfstate.backup`, `*.p12`, `*.pfx`, `*.jks`,
  `*.keystore`, `.kube/config` and `.docker/config.json`. Matching folds
  paths the way the Trace CLI does: case-insensitive, `\` treated as a
  separator, and a leading `./` and invisible zero-width or bidirectional
  control characters ignored.

Built-in exclusions apply to the path inside `--repo`, so pointing `--repo`
at a directory such as `vendor/lib` indexes that directory.

A file that becomes ignored or excluded is removed from the index by the next
successful generation.

### `.traceignore`

A `.traceignore` file at the repository root excludes more paths, with the
same syntax the Trace CLI uses for capture:

```gitignore
# A directory prefix.
generated/
# A relative path.
internal/legacy.go
# A single-level glob. Without a slash it is matched against each path element.
*.pb.go
```

Blank lines and lines starting with `#` are skipped; a comment cannot follow
a pattern on the same line. Negation (`!pattern`) and `**` are not supported; a file that uses them, or
one larger than 64 KiB, makes indexing fail rather than guess. An excluded
file's symbols disappear on the next successful generation.

## How a refresh stays incremental

1. **Stat key.** A source whose size, modification time, inode change time,
   device and inode all match the previous generation is neither read nor
   hashed. Any write changes the inode change time even when a tool restores
   the modification time, and an atomic replace changes the inode.
2. **Content hash.** Other sources are read and SHA-256 hashed. A file that
   was touched but is byte-identical is not re-analyzed.
3. **Racy window.** A file changed within two seconds of the start of an
   index has no trusted stat key and is hashed again next time. This covers
   filesystems with coarse timestamps.
4. **Parse.** Changed sources are hashed and parsed by a bounded worker pool:
   up to 16 workers, at most 64 sources and 64 MiB of source in flight. A
   single writer stores their results in walk order, so a generation is
   identical to a sequential one.
5. **Resolve.** Relationship targets, and the Go type pass, are recomputed
   for the repository when any file changed or was deleted.
6. **Commit.** Changed files are replaced and deleted files, symbols,
   relationships and search entries are removed in one transaction.

A refresh with no changed or deleted file, a complete previous type pass and
unchanged Go file entries (names and types, including ignored and symlinked
files) in every type-checked directory skips resolution entirely, unless the
module paths or their selection by `go.work` changed. Editing an existing
`go.work` can therefore refresh targets without reparsing unchanged sources.
Creating or removing the workspace file changes import hints and invalidates
source caches. The resolution fingerprint is stored in the pass record
(`go_types.go_dirs_digest` in
`health`), so a pass written by a binary that did not record it is redone
once. Go sources skipped by their stat key are read only when the type pass
runs. Editing only a `tsconfig.json` refreshes relationship targets without
reparsing unchanged sources. Embeddings of unchanged symbols are reused.

Platforms without an inode change time (Windows) hash every source on every
refresh. Switching between the default and Tree-sitter builds invalidates the
cache and re-analyzes everything.

## Watch mode

`trace-graph analyze --watch` keeps a standalone index current without the
Trace daemon. After the first index it polls `CheckFreshness` every
`--interval` (default 1s): one source listing plus a stat per source, hashing
only sources whose stat key changed. When the working tree stays stale for
`--debounce` (default 500ms), it runs the same incremental refresh described
above. A burst of edits therefore becomes one refresh, and a re-index that
fails (for example while another process holds the SQLite writer) is reported
and retried after the next quiet period, with the previous generation intact.
Ctrl-C or SIGTERM stops it cleanly. It reads no daemon state and works in any
source directory, Git checkout or not.

## Integrity

- **All or nothing.** A failed scan, a limit failure or a failed database
  write leaves the previous generation intact.
- **Readers are not blocked.** Lookup commands open the index read-only,
  never create or migrate it, and answer from the last committed generation
  while a refresh runs.
- **One writer.** Write transactions reserve the SQLite writer before reading
  cached generations. Concurrent first opens retry transient WAL setup
  contention. A second `analyze` waits for the first and fails with `index in
  progress in another process (or analysis deadline exceeded); retry after it
  completes` if it cannot get the writer in time.
- **Anchored reads.** Source reads are anchored to the repository root. A
  source beneath a directory that was replaced by a symlink is skipped (Git
  treats it as deleted). An open cannot leave the root, does not block on a
  FIFO and must yield the regular file that was checked.
- **Isolated Git.** Every Git command (indexing, `cochange`, `compare`,
  `inspect changes`) drops ambient `GIT_*` variables, so a hook's `GIT_DIR`,
  `GIT_WORK_TREE`, `GIT_INDEX_FILE` or `GIT_CONFIG_*` cannot redirect it to
  another repository, index or configuration. Indexing, `cochange`, `compare`
  and `inspect changes` run Git with `core.fsmonitor` disabled, lazy fetches
  prohibited, replacement objects ignored and optional locks off; `inspect
  changes` also passes `--no-ext-diff` and `--no-textconv`.
- **Confined `.git/info/exclude` writes.** Local exclude patterns are written
  through `os.OpenRoot` only inside a verified regular `.git` directory or
  linked worktree/submodule gitdir that points back to the checkout; symlinks
  at `.git`, `info`, or `exclude` are rejected rather than followed.
- **Same-line collisions** are recorded as file warnings instead of failing
  the index; see
  [languages](languages.md#same-line-declarations).

## Schema and analyzer upgrades

Schema upgrades run when `analyze` or `refresh` opens the index (SQLite
`PRAGMA user_version`; the current schema is 6), under one write transaction,
so a second opener cannot clear a newly written generation. Upgrades never
change source files.

- An index older than schema 3 is cleared once; run `trace-graph analyze`
  again to rebuild it.
- Schema 4 adds split identifier words to the search index in place. Until
  that upgrade has run, read-only lookups fall back to name prefixes.
- Schema 5 drops older embedding vectors, which the same run recomputes.
  Removed symbols cascade to their embeddings, and orphan embeddings are
  cleaned on upgrade.
- Schema 6 adds per-file stat keys.

Within schema 6, the table `stored_calls` was added without a new number: an
older binary ignores it and still keeps it correct when it rewrites a file.

The default JavaScript analyzer caches the public names of modules whose
exports it can enumerate. Cached names belong to the same file generation
as the source digest. Replacing or removing a file also removes its names.
Commit comparisons collect names directly from committed files in memory.

A new analyzer version (`inventory-v25`, `treesitter-v12`) triggers one full
re-analysis. Existing data is kept until that refresh succeeds.

## Limits

| Limit | Value |
| --- | --- |
| Indexing deadline | 1 minute |
| Source file size | 8 MiB; a larger file is skipped with a warning |
| Total source size | 512 MiB |
| Files | 100,000 |
| Git path listing | 4 MiB |
| `.traceignore` | 64 KiB |
| Go source retained for the type pass | 32 MiB per index |
| Go configuration | 1 MiB each for the root `go.work` and each `go.mod`, 8 MiB total for nested module reads |
| Dispatch edges | 32 per interface call, 100,000 per repository |
| `tsconfig.json` reads | 64 KiB per file, 4 MiB per analysis, 16 inheritance levels |
| Named re-export forwards followed | 16 |

A source file over 8 MiB is left out of the index and recorded as a
[file warning](commands.md); the rest of the repository is indexed, and the
file is picked up once it is small enough. Exceeding another indexing limit
fails the run and preserves the previous generation.

The Go type pass has softer budgets. A checkout with more than 32 MiB of Go
keeps syntax evidence for every Go call. The pass stops starting packages
after 20 seconds, or 15 seconds before the indexing deadline. A pass cut
short is recorded as partial (`go_types.status` in `health`) and completed by
the next refresh, even when no file changed. It never loads packages from
outside the repository.

Lookup limits (deadlines, result caps) are listed per command in the
[command reference](commands.md).

## Performance

All numbers here were measured on 2026-12-06 with the default build of the
0.0.1 candidate, on one machine:

- Intel Core i7-13620H (10 cores, 16 threads), 62 GiB RAM, NVMe SSD, ext4
- Ubuntu 24.04.3 LTS, Linux 7.0, Go 1.27.4, Git 2.43.0
- The machine was shared with other builds during every run, and an idle
  machine was not available to measure. There are two runs of the same
  commands: one at load average 13 to 23 on 16 threads ("moderate load") and
  one at load average 35 to 42 ("heavy load"). Wall-clock times roughly
  doubled under heavy load, so both are pessimistic for this hardware; the
  counts and index sizes were identical in both runs.

Method: `/usr/bin/time -f '%e s %M KB' trace-graph --repo REPO --db
SCRATCH/graph.db analyze`, with the index directory outside the repository
and deleted before each cold run. "Peak memory" is the maximum resident set
size.

### trace-cli

[trace-cli](https://github.com/UseTrace-SI/trace-cli) at commit `29de899`:
528 tracked files, 490 indexed, 453 Go files with 2.6 MB of Go source.
Result: 3,476 symbols and 27,050 call sites, of which 5,333 resolved (5,312
typed, 21 lexical), 755 dynamic and 20,962 unresolved (calls into the
standard library and dependencies); 113 `implements`, 361 `dispatch`, 130
`import`, 6 `extends` and 4 `route` edges.

| Run | Moderate load | Heavy load | Peak memory |
| --- | --- | --- | --- |
| Cold index | 2.14, 2.22, 2.79 s | 4.62, 5.16, 5.20, 5.60, 5.79 s | 84–97 MB |
| Refresh, nothing changed | 0.03–0.05 s | 0.05–0.11 s | 21–23 MB |
| Refresh after editing one Go file (3 runs, on an exported copy) | 0.87, 0.93, 1.01 s | 1.92, 2.07, 2.24 s | 82–88 MB |
| Refresh after editing one non-source file | 0.04 s | 0.13 s | not recorded |

The index file was 51.8 MB. A one-file edit re-parses that file and then
recomputes relationship targets and the Go type pass for the repository,
which is what that second or two is spent on.

Lookups on that index, one run each under moderate load: `query`, `def` and
`impact` 0.01 s or less; `neighbors` 0.04 s; `health` 0.09 s; `context`
0.11 s. Under heavy load: `query`, `symbols` and `impact` 0.01 s; `def`,
`inspect dead-code`, `inspect boundaries`, `health` and `report`
0.05–0.10 s; `context` (with and without `--semantic`) 0.17 s; `neighbors`
0.45 s; `snapshot` 0.49 s. Peak memory was 14–32 MB.

### Python 3.12 standard library

`/usr/lib/python3.12` as shipped by Ubuntu, not a Git checkout: 568 indexed
files, 10.7 MB of source. Result: 16,245 symbols and 35,652 call sites, of
which 8,109 resolved lexically.

| Run | Moderate load | Heavy load | Peak memory |
| --- | --- | --- | --- |
| Cold index | 5.58, 7.81 s | 7.22, 8.37, 15.36 s | 73–82 MB |
| Refresh, nothing changed | 0.07 s | 0.04–0.05 s | 23 MB |

The index file was 81 MB.

### Go toolchain `cmd` tree

`$(go env GOROOT)/src/cmd` of Go 1.27.4, not a Git checkout: 2,035 indexed
files, 30.6 MB of Go source. Result: 53,763 symbols and 228,160 call sites,
of which 151,628 typed.

| Run | Moderate load | Heavy load | Peak memory |
| --- | --- | --- | --- |
| Cold index | 25.69, 29.74, 36.22 s | 49.58, 54.67, 55.73 s | 353–621 MB |
| First refresh afterwards | 0.17 s | 26.81 s | 25 MB (moderate load) |
| Later refreshes, nothing changed | 0.15–0.44 s | 0.35–0.43 s | 25 MB (moderate load) |
| `health` | 1.09, 1.35, 1.40, 1.96 s | failed: `context deadline exceeded` | 23 MB (moderate load) |

The index file was 476 MB. Three things to take from this tree:

- Under moderate load the cold index used 26 to 36 seconds of the one-minute
  indexing deadline. Under heavy load it came within seconds of it. A larger
  tree, a slower machine or a busier one will hit the deadline, fail, and
  keep the previous generation. There is no flag to raise it.
- Under moderate load the Go type pass finished inside the cold run
  (`go_types.status` was `complete` after the 36.22 s run, and the first
  refresh had nothing left to do). Under heavy load the cold run reached
  the type-pass time budget, so the pass was recorded as partial and the
  first refresh afterwards finished it. That is the 26.81 s cell.
- `trace-graph health` has a two-second deadline. On this index it took 1.1
  to 2.0 s under moderate load and failed with `context deadline exceeded`
  under heavy load. Other lookups were not measured on it.

Lexical analysis is linear in file size: body searches are bounded per
declaration and brace bodies are matched once per file. Per-file relationship
deletes use a `(repo, file)` index, so a cold index grows with the repository
rather than with files times relationships.
