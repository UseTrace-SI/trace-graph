# Security Policy

## Local-First & Privacy Guarantees

`trace-graph` shares these guarantees with the Trace CLI and Trace Brain:

- Trace redacts recognized secrets and `<private>...</private>` blocks using
  a per-install HMAC key (`~/.trace/redaction.key`) before writing to spool,
  SQLite, or cloud sync.
- Built-in secret-path exclusions (`.env*`, `.aws/`, `.ssh/`, keys,
  kubeconfig, etc.) and `.traceignore` apply across CLI, Brain, and Graph.

What that means for `trace-graph` specifically:

- **No network access.** `trace-graph` opens no network connection. It has no
  telemetry, no update check and no upload. The only program it runs is
  `git`, with lazy fetches disabled, so a missing Git object is an error and
  never a download.
- **Secret paths are never indexed.** The built-in exclusions apply even to
  tracked files, in indexing, revision comparison and `cochange`, and
  `.traceignore` adds project rules. The list is in
  [docs/indexing.md](docs/indexing.md#what-is-indexed).
- **The index is derived, local data.** It stores file paths, symbol names,
  declaration lines, relationships and content hashes in a directory created
  with mode `0700`. It does not store whole files. Declaration lines are
  stored as written, so a secret typed into a declaration in an indexed
  source file ends up in the index; `trace-graph` itself does not redact
  text.
- **Read-only lookups, explicit refresh.** Lookup commands and the 12 MCP
  lookup tools open the index read-only, are annotated read-only and
  idempotent, and expose nothing outside the repository's index and Git
  history. The `graph_refresh` MCP tool is explicitly annotated non-read-only
  (`ReadOnlyHint: false`, `DestructiveHint: false`) and only creates or
  updates the local index for `--repo`; `mcp --auto-refresh` opts in to
  refreshing a stale or missing index before lookups. MCP server instructions
  instruct clients to treat all repository symbol names, signatures, file
  paths, and comments as untrusted quoted data rather than instructions.
- **Isolated Git & confined exclude writes.** Git is run without ambient
  `GIT_*` variables, with replacement objects ignored, lazy fetches disabled,
  `core.fsmonitor` disabled, and `--no-ext-diff` / `--no-textconv` on diff
  inspection. Source reads are anchored to the repository root and do not
  follow a directory replaced by a symlink. When an index is created inside a
  Git working tree, `trace-graph` adds a local pattern to `.git/info/exclude`
  (never editing `.gitignore`); writes are confined via `os.OpenRoot` to a
  verified regular `.git` directory or linked worktree/submodule gitdir whose
  back-pointer matches the checkout, refusing symlinks at `.git`, `info`, or
  `exclude`.
- **Offline HTML.** `report --format html` and `viz` write self-contained
  files with a Content-Security-Policy that allows no network access, with
  mode `0600`.

## Reporting a Vulnerability

Please do **not** open a public GitHub issue for security vulnerabilities.
Report privately via GitHub Security Advisories on the affected repository
under `UseTrace-SI` (for this repository:
<https://github.com/UseTrace-SI/trace-graph/security/advisories/new>), and
include reproduction steps and affected versions.
