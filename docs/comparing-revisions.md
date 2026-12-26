# Comparing revisions

`trace-graph` can tell you which symbols changed between two states of a
repository. There are two mechanisms:

| | `snapshot` + `changes` | `compare` |
| --- | --- | --- |
| Compares | a saved snapshot of the index with the current index | two Git commits |
| Needs | an index; no Git | a Git working tree; no index |
| Sees | the checkout as indexed, including uncommitted work | committed content only |
| Writes | nothing but the snapshot file you redirect to | nothing |

Both compare *observed symbols* by content hashes. Neither is a proof of
behaviour, a type-checked diff or a complete file-level Git diff.

For the tests that can reach what changed between two commits, use
[`trace-graph tests --base REF`](commands.md#tests).

## snapshot

```sh
trace-graph snapshot > before.ndjson
```

Streams the index as versioned `trace.graph/v1` NDJSON from one read
transaction, so the export is consistent even while a refresh runs:

1. one `metadata` record: the format name, repository, index time and the
   analyzer description with its limitations;
2. `symbol` records with the stored ID, file, name, kind, line, `end_line`,
   signature and `source_hash`;
3. `relation` records;
4. one final record, `{"records":N,"truncated":false,"type":"complete"}`.

A missing completion record means the export was interrupted. `--limit`
(default 100,000, at most 1,000,000) bounds the symbol and relationship
records; a capped export ends with `"truncated": true`. The command has a
ten-second deadline and never creates or migrates an index.

Go AST and Tree-sitter symbols have syntax-span hashes covering the whole
declaration. Lexical-inventory symbols hash only their declaration line.

## changes

```sh
trace-graph snapshot > before.ndjson
# ... edit, then ...
trace-graph analyze
trace-graph changes --base before.ndjson
```

Compares a complete snapshot with the current index and prints JSON with a
`changes` array. Change kinds:

| Kind | Meaning |
| --- | --- |
| `added`, `removed` | the symbol exists on one side only |
| `signature_changed` | same symbol, different signature |
| `source_changed` | same signature, different source hash |
| `moved` | same content at a different line |
| `file_moved` | same content in a different file |
| `ambiguous` | overloads or same-named symbols that cannot be paired one to one |
| `unverified` | one side has no source hash to compare |

Requirements, each with its own error:

- The snapshot must be a regular file of at most 64 MiB (`--base requires a
  complete trace-graph snapshot file`).
- It must be complete and uncapped (`snapshot is truncated or has an invalid
  record count`).
- It must come from the same repository path and the same analyzer build
  (`snapshot analyzer differs; compare snapshots produced by the same parser
  build`).

After upgrading from an index without source hashes, run `refresh` once to
populate them.

## compare

```sh
trace-graph compare --base main --head HEAD
```

Compares the symbols of two locally available Git commits. `--head` defaults
to `HEAD`. Through the Trace CLI:
`trace --repo /path/to/repo graph compare --base main --head HEAD`.

How it works:

- Each reference is resolved once to a commit ID.
- Raw Git objects are analyzed in memory, into two ephemeral in-memory
  indexes. The checkout, the Git index, refs and the stored code map are
  untouched.
- `--repo` must be the working-tree root. Subdirectories and bare
  repositories are refused.
- Only local objects are used. Git 2.45 and newer is run with
  `--no-lazy-fetch`; older releases use the `GIT_NO_LAZY_FETCH` environment
  fallback. A missing object fails the comparison without a fetch.
- Object replacements, checkout filters, symlinks and submodules are skipped.
- Built-in secret exclusions apply, together with the union of the current,
  base and head `.traceignore` rules, to both revisions.
- An invalid policy, or an ambiguous same-line symbol identity, fails the
  comparison. An error emits no partial report.

### The report

One JSON object:

| Field | Content |
| --- | --- |
| `repo`, `base_commit`, `head_commit` | repository path and the exact commit IDs |
| `base`, `head` | per-revision counts: `files`, `excluded`, `non_regular`, `observations`, `source_bytes` |
| `changes` | symbol changes, with `before` and `after` locations and hashes |
| `analysis` | analyzer description and limitations |
| `policy_hash`, `exclusions` | hash of the exclusion policy; `current_and_both_commits` |
| `source_mode` | `local_git_objects` |
| `signatures` | `sha256_only`: the report carries source and signature hashes and symbol locations, never raw source or signature text |
| `rename_detection`, `file_renames`, `rename_ambiguities` | file rename results (below) |
| `symbol_rename_detection`, `symbol_renames`, `symbol_rename_ambiguities` | symbol rename results (below) |

Change kinds are those of `changes`, plus `renamed` when rename detection is
on. A name and kind present on both sides is classified as the same symbol
moved or edited.

### Limits

| Limit | Value |
| --- | --- |
| Deadline | 2 minutes |
| Tree listing | 4 MiB and 100,000 entries per revision |
| Source | 8 MiB per file, 512 MiB per revision |
| Symbol and relationship observations | 500,000 rows per revision |
| Policy file, signature | 64 KiB each |
| Symbol metadata | 32 MiB per revision |
| Output | 32 MiB |

### Go in a comparison

The default analyzer type-checks in-repository Go calls from each commit's
blobs and file inventory. It resolves statically known receiver methods,
including promoted methods where the package inventory supports the result.
It checks the host's Go build variant without cgo and limits retained Go
source to 32 MiB per revision. Review evidence and `tests --base` use each
commit's own [nested modules and root workspace](languages.md#go). They
read up to 1 MiB per Go configuration file, with an 8 MiB total budget for
nested module files. Vendor directories stay excluded. Missing package files and
unmodeled dependency types can leave calls unresolved. `base_go_types` and
`head_go_types` (in review evidence) give the pass status, file and package
counts, and type errors. The Tree-sitter build keeps its syntax-only Go call
observations. All call counts describe the analyzed files and this resolver's
static evidence.

TypeScript path aliases use the `tsconfig.json` of each commit.

## Rename detection

Off by default: without these flags a moved or renamed file shows up as
removed and added symbols.

### Exact file renames: `--detect-renames`

Pairs unique exact-content source-file relocations with the same extension
(`rename_detection`: `unique_exact_content_same_extension`).

- SHA-256 is computed from the committed bytes already analyzed.
- Both paths must be absent from the other tree, including as a directory or
  symlink.
- Exactly one eligible source with that content and extension may exist in
  each revision. Only deleted and added source files with the same extension
  are considered.

The report adds `file_renames` with original and new paths and whole-file
hashes. Matched symbols keep both locations and use `file_moved`; ambiguous
overloads remain explicit. Files without observed symbols can still appear in
`file_renames`. Duplicate-content candidates appear in `rename_ambiguities`
with matching counts, and their symbols keep ordinary added/removed changes.

### Symbol renames: also `--detect-renames`

The same flag pairs renamed symbols (`symbol_rename_detection`:
`name_normalized_body`). Declarations with body extents (Go, the
declaration-aware lexical languages, Tree-sitter) are compared by their
comment-masked tokens with their own name replaced. A removed and an added
symbol of the same kind and a different name pair as:

- `identical_body`, when that body is unique on both sides. Confidence is 1,
  or 0.75 for bodies under 12 tokens.
- `similar_body`, when each is the other's best match with an estimated token
  trigram similarity of at least 0.7 and a margin of 0.1. Confidence is that
  similarity, scaled by 0.9 when the name-normalized signature differs.

Each pair becomes one `renamed` change and a `symbol_renames` entry with both
locations, hashes, evidence, confidence, body similarity and signature match.
Identical bodies that could pair more than one way appear in
`symbol_rename_ambiguities` and keep their changes. Above 250,000 candidate
pairs only identical bodies are paired (`identical_body_only`).

### Edited file renames: `--detect-edited-renames`

Includes edited moves along with the exact and symbol matches. The additional
pass compares same-extension text files whose old and new paths are absent
from the opposite trees. It measures the shared byte fraction of trimmed,
comment-masked lines against the larger file's analyzed lines.

A move needs at least 70% overlap and four distinct shared lines of eight or
more bytes totalling at least 128 bytes. Each side must be the other's best
match by at least 10 percentage points. Competing matches and identical
copies are recorded as ambiguities instead of pairing their symbols.

The `edited_file_renames` report gives the status, both paths and committed
hashes for each move, the similarity percentage, and ambiguities. The pass
uses up to 512 candidate files, 16 MiB of source, 200,000 distinct lines
across the files and six million pairwise line lookups. If it reaches a
budget, it reports `budget_exceeded` and keeps the exact results. Treat
scores as content evidence.

## Review evidence

```sh
trace-graph compare --base main --head HEAD --review-evidence
```

`--review-evidence` returns a compact protocol-1 JSON report made for a code
review of a committed change; `trace review --with-impact` uses it. It is
bounded to 1 MiB of output.

**Changed symbols.** Up to 24 substantive symbol changes, with removals and
signature changes first, and up to six resolved direct call sites per symbol
per revision. When the symbol cap is reached, the report takes turns among
files within each kind of change, ranking each file's changed symbols by the
larger of their base and head distinct-caller-file counts. Caller locations
belong to the labelled revision. The report counts omitted changes and flags
capped caller lists.

**Upstream paths.** The optional `upstream` field traces up to three calls
and 24 caller symbols per changed symbol and revision. It reports up to three
indirect caller paths and three candidate test files reached through resolved
calls. Each path lists the declarations nearest to the changed symbol first.
The report flags partial paths when it reaches a traversal cap or exhausts
the three-second upstream budget or the output limit.

**Test candidates.** Go candidates use `_test.go`. JavaScript and TypeScript
candidates use `.test` or `.spec` before the source extension and appear in
`js_test_paths`. The default analyzer can follow simple inline `test` and
`it` callbacks tied to `node:test`, Vitest or `@jest/globals`, including
inside their imported `describe` and `suite` callbacks. This uses static
calls and filename conventions, without loading test-runner configuration.

**HTTP route tests.** The default analyzer also reports up to three HTTP
route test candidates in `route_tests`. It matches a literal `Request` path
and a known HTTP method to a unique literal registration on the same Hono
app. It recognizes the GET default, common literal methods in simple option
objects, and Hono's HEAD-to-GET dispatch. The test can build the request
directly or use one local forwarding helper. Dynamic options can yield a
path-only match when the registration is unique for the path; method matches
have priority over path-only matches. The reported line is the request site,
and `method` is present for a known method. Middleware and test outcomes
require reading or running the test.

**Coverage.** `base_call_coverage` and `head_call_coverage` report observed
and resolved static calls across each ephemeral index. `by_extension` breaks
down each count and also reports type-checked Go targets, dynamic calls, and
Go built-in calls or type conversions.

**Scoping.**

- Repeat `--review-file` to apply the changed-symbol limit to an exact set of
  files. Both revisions are still indexed in full, so a caller can be found
  in another file.
- `--review-policy-rev REF` also applies the `.traceignore` committed at
  another local commit. Trace passes the original pull-request merge base
  here for a follow-up review.

**File moves.** Review evidence pairs exact and edited file moves by default.
A paired symbol has a `file_move` entry with its evidence kind and overlap
percentage; the base and head locations carry the old and new paths.
`edited_rename_status` records whether the edited-rename pass completed. Use
`--detect-edited-renames=false` for unpaired review evidence, or
`--detect-renames` for exact file matching and symbol rename detection.
