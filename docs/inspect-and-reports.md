# Inspection and reports

These commands answer questions about a codebase as a whole rather than about
one symbol. All of them read the index (or, for `cochange`, Git history) and
change nothing but the output file you ask for. Flags are listed in the
[command reference](commands.md).

They work from resolved call edges. Read
[languages and precision](languages.md) first if the numbers look low: calls
into dependencies and dynamic calls are never edges, and a Tree-sitter build
resolves no calls at all.

## inspect changes

*Which symbols does my uncommitted work touch?*

```console
$ trace-graph inspect changes
go.mod  lines 4-5
  (no symbols)
src/auth.ts  lines 13-13
  src/auth.ts:12  func  check
```

Each hunk of `git diff HEAD` is matched against the line ranges of indexed
symbols. Follow up with `trace-graph impact check` to see what depends on a
touched symbol.

- Symbol ranges come from the index. If your edit moved declarations, run
  `trace-graph analyze` first.
- Only tracked files appear; untracked files are not in `git diff`.
- Prints `no changes` for a clean tree. Needs a Git checkout.

## inspect trace-path

*How does this function reach that one?*

```console
$ trace-graph inspect trace-path Execute versionCmd
Execute -> newRoot -> versionCmd
  internal/cli/root.go:116  func  Execute
  internal/cli/root.go:27  func  newRoot
  internal/cli/root.go:133  func  versionCmd
```

A breadth-first search over resolved `call` edges, so the path is a shortest
one. `no path between symbols` means no chain of resolved calls exists in
that direction, not that the code cannot get there: interface dispatch,
callbacks and dependency code are not followed.

## inspect dead-code

*What has no caller?*

Lists functions and methods that nothing in the index calls, dispatches to,
references as a value (callbacks, handlers, method values) or registers as a
route handler. Entry points and tests (`main`, `init`, `Test*`, `Benchmark*`,
`Example*`, `Fuzz*`, `test_*`, and files matching `_test.`, `.test.`, `.spec.`
or `/testdata/`), exported Go functions of importable packages (outside `main`
and `internal/`), cgo exports, `//go:linkname` targets, and languages whose
calls this build does not record are skipped automatically.

Each result carries a `confidence` (`high` or `low`) and, for `low`, a
`reason` (such as an exported method that may satisfy an external interface,
a method that an interface of its package declares, a use of the same name
whose target is unknown, a use in a Go file with a syntax error, build variants declared in multiple files of a
package, lexical-only call resolution, or a skipped or partial Go type pass). Only high-confidence candidates are
printed by default; pass `--all` to include low-confidence candidates, and
`--exclude GLOB` (repeatable) to skip files matching a `path.Match` glob or
directory prefix.

Treat the list as high-signal candidates rather than proof: reflection,
cross-module interfaces, and unindexed entry points can still invoke code that
appears uncalled locally.

## inspect boundaries

*Which packages exist, and where do calls cross between them?*

```console
$ trace-graph inspect boundaries
boundaries:
  cmd/trace-graph|main  (1 symbols)
  internal/cli|cli  (219 symbols)
  internal/store|store  (25 symbols)
cross-boundary calls:
  main -> Execute  [cmd/trace-graph|main -> internal/cli|cli]  cmd/trace-graph/main.go:11
```

Output shortened. For Go the boundaries are packages, which makes this a
quick check of layering: every line under `cross-boundary calls` is a
dependency from one package on another. For TypeScript, JavaScript, Python,
Rust and Java the stored namespace is a scope inside a file
(`lex:<file>#<container>`), so the list is much finer-grained there.

## inspect complexity

*Where is the call graph thickest?*

```console
$ trace-graph inspect complexity --limit 3
  20  internal/graph/analyze_default.go:101  func  analyzeFile  (callers 3, callees 19, dispatch 0)
  19  internal/graph/index.go:154  func  analyzeRepo  (callers 1, callees 18, dispatch 0)
  18  internal/cli/root.go:26  func  newRoot  (callers 14, callees 17, dispatch 0)
Partial result: limit reached.
```

Ranks functions and methods by `score = 1 + distinct resolved callees`, with
distinct callers and dispatch targets alongside. It is a graph-only
heuristic and a lower bound, not cyclomatic complexity: the index stores
relationships, not branches. Use it to pick where to look, then read the
code.

## cochange

*Which files tend to change together?*

```console
$ trace-graph cochange --max-count 200
16  internal/graph/analyze_default.go  <->  internal/graph/analyze_treesitter.go
12  internal/graph/index.go  <->  internal/store/store.go
```

Counts how often two files appear in the same commit across the last
`--max-count` commits and prints the 20 most frequent pairs that occurred at
least twice. It is evidence from history, independent of the code map: a
pair with no call edge between its files is often a hidden coupling (a
schema and its reader, a default and a Tree-sitter variant of one file).

Source files and common configuration files are paired; lockfiles, secret
paths, generated state and `.traceignore`d paths are not. The exact rules are
in the [command reference](commands.md#cochange).

## health

*How much of this index can I trust?*

`trace-graph health` prints file, symbol and call counts, call sites by
resolution and the record of the Go type pass. The useful ratio is
`resolved_calls` to `calls`, read together with `call_resolution`:

```json
{
  "files": 490,
  "symbols": 3476,
  "calls": 27050,
  "resolved_calls": 5333,
  "unresolved_calls": 21717,
  "call_resolution": {"typed": 5312, "lexical": 21, "dynamic": 755, "unresolved": 20962}
}
```

Those are the numbers for trace-cli (shortened). `unresolved_calls` counts
every call site without a target, so it is the `unresolved` and `dynamic`
resolutions together (20,962 + 755). Most unresolved call sites
in a Go repository are calls into the standard library and dependencies,
which are outside the index by design. `files_with_warnings` above zero, or a
`go_types.status` other than `complete`, is worth a look.

## report

*Give me an overview I can read or hand to someone.*

```sh
trace-graph report                                # Markdown on stdout
trace-graph report --top 30 > ARCHITECTURE.md
trace-graph report --format html -o report.html   # self-contained page
trace-graph report --json                         # the data behind both
```

The report has five parts:

1. **Totals**: repository, index time, files, symbols, resolved and
   unresolved calls.
2. **Symbol breakdown** by kind.
3. **Hotspot files**: the `--top` files by symbols, with inbound and outbound
   resolved calls.
4. **Most-connected symbols**: the `--top` symbols by inbound and outbound
   calls.
5. **Call edges**: up to 200 resolved caller/callee pairs with their
   resolution.

The HTML report is one file with inline styles and script. Its
Content-Security-Policy allows no network access, so it loads no fonts,
scripts or images from anywhere and works offline from disk. It has a filter
box over files, symbols and edges and a print stylesheet. The file is written
with mode `0600`.

Without `-o`, `--format html` writes `./graph-report.html` in the current
directory, not in the repository's index directory. Keep generated reports
out of version control unless you mean to commit them: they contain file
paths, symbol names and signatures.

## viz

*Let me look around.*

```console
$ trace-graph viz -o graph.html
wrote graph.html (994 nodes, 2530 edges)
```

Writes one HTML file with every file and symbol as a node, `contains` edges
from files to their symbols, and resolved call edges between symbols. You can
search nodes, click one for its kind, location and signature, drag to pan,
scroll to zoom and reset the view. Like the report it is self-contained, has
a Content-Security-Policy without network access, and is written with mode
`0600`. The default output is `./graph.html` in the current directory.

The page embeds the whole graph with no cap, so its size grows with the
index (about 0.6 MB for this repository's 884 symbols). For a large
repository prefer `report`, which is bounded.

For text diagram formats, use `--format mermaid` or `--format dot`:

```console
$ trace-graph viz --format mermaid --limit 5
graph LR
  n0["cmd/trace-graph/main.go"]
  n1["main"]
  n2["internal/cli/changes.go"]
  n3["symbolChange"]
  n4["changesCmd"]
  n0 --> n1
  n2 --> n3
  n2 --> n4
```

Mermaid renders as a flowchart and DOT as a Graphviz digraph, with file and
symbol nodes, `contains` edges and resolved call edges. `--limit` caps nodes
(default 200); at most four edges per node are kept. Both formats go to
stdout unless `-o` names a file.
