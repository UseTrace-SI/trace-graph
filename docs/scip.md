# SCIP import

[SCIP](https://github.com/sourcegraph/scip) is a language-neutral index
format written by compiler-backed indexers. `trace-graph import-scip` reads a
binary SCIP index and stores its symbols and references as code-map symbols
and edges with resolution `scip`. It is a way to get compiler-resolved
relationships for a language where the built-in analyzers only inventory
declarations or resolve few calls.

```console
$ trace-graph --repo /path/to/repo --db /path/to/scip-graph.db import-scip index.scip
imported SCIP index: 2 documents, 5 symbols, 3 relations (1 implements)
```

`trace-graph` does not produce SCIP indexes and does not run an indexer. You
create `index.scip` with the SCIP indexer for your language, then import the
file. The decoder is pure Go and needs no extra dependency.

## What is imported

- **Symbols.** Every definition occurrence of a non-local symbol becomes a
  symbol, with kind `func`, `method`, `type`, `var`, `module` or
  `symbol`. Its signature is the SCIP symbol string and its line is the
  definition's line.
- **References.** Every other occurrence of an imported symbol becomes a
  `call` edge with resolution `scip`. The edge starts at the nearest
  preceding definition in the same file. That is an approximation of "the
  enclosing declaration", and it means *references* of every kind (not only
  calls) appear as `call` edges.
- **Implementations.** `is_implementation` relationships become `implements`
  edges.

Documents whose path is absolute, contains `..`, is a secret or dependency
path, or is excluded by `.traceignore` are skipped, as in
[indexing](indexing.md#what-is-indexed). `local` symbols are skipped.

Afterwards `query`, `def`, `neighbors`, `impact`, `context`, `inspect`,
`report` and the MCP tools work on the imported data like on any index.

## Limits

| Limit | Value |
| --- | --- |
| Index file | 64 MiB |
| Documents | 100,000 |
| Symbols | 500,000 |
| Relations | 500,000 |
| Deadline | 2 minutes |

`--json` prints the counts, and `truncated` when a count limit was reached.

## Use a separate database

The import is a one-shot load, not part of incremental indexing, and the two
do not mix well in one database in this version:

- `import-scip` atomically replaces all prior symbols, relations, warnings,
  and cache metadata for the target `--repo` inside the transaction (leaving
  other repositories sharing the same `--db` untouched), so stale symbols do
  not survive a re-import.
- A later `analyze` or `refresh` that runs on the same database and `--repo`
  will overwrite or reset `scip` edges during native resolution, because
  `import-scip` does not populate `file_cache_v2`.
- The Trace daemon refreshes a project's default index automatically, so
  SCIP data imported there does not last.

So keep SCIP data in its own database and point lookups at it with `--db`:

```sh
trace-graph --repo . --db .trace-graph/scip.db import-scip index.scip
trace-graph --repo . --db .trace-graph/scip.db neighbors check
trace-graph --repo . --db .trace-graph/scip.db mcp
```

Do not run `analyze` or `refresh` on that database. When the code changes,
regenerate `index.scip`, delete the database and import again.

If SCIP data was imported into an index that `analyze` has since refreshed
and lookups look wrong, delete that index and run `trace-graph analyze`.
