# Languages and precision

`trace-graph` does not treat every language the same way, and it says so in
its output. This page lists what each analyzer extracts, how relationships are
resolved, and where the analysis stops. `trace-graph capabilities` prints the
analyzer and limitations of the binary at hand.

## Support matrix

File extensions are matched case-insensitively.

| Language (extensions) | Default build (`inventory-v25`) | Tree-sitter build (`treesitter-v12`) |
| --- | --- | --- |
| Go (`.go`) | `go/parser` declarations (func, method, type, var/const) with extents; calls resolved package-wide by `go/types` (`typed`) or syntax evidence; `implements` and interface `dispatch` edges; net/http, gorilla, chi, gin and echo routes | grammar declarations; calls observed, targets unresolved; no type pass |
| TypeScript / JavaScript (`.ts` `.tsx` `.mts` `.cts` `.js` `.jsx` `.mjs` `.cjs`) | declaration-aware lexical analysis: declarations with extents and containers, calls resolved through same-file declarations and explicit imports, imports resolved to repository files, `extends`/`implements`, Express/Hono routes | grammar declarations; calls observed, unresolved; imports and routes from the shared lexical extractor, resolved to module files |
| Python (`.py`) | as TypeScript/JavaScript; FastAPI/Flask decorator routes | as TypeScript/JavaScript; decorated route functions are handler targets |
| Rust (`.rs`), Java (`.java`) | as TypeScript/JavaScript (Rust `crate::`/`self::`/`super::` and `mod` files; Java class files and same-package classes) | grammar declarations; calls observed, unresolved; imports from the shared extractor |
| C (`.c`), C++ (`.cc` `.cpp` `.cxx`), headers (`.h` `.hh` `.hpp` `.hxx`) | lexical inventory: line-level declarations (classes, structs, enums), no calls | grammar declarations (functions); calls observed, unresolved; headers use the C++ grammar |
| Ruby (`.rb`) | lexical inventory | grammar declarations (methods); calls observed, unresolved |
| C# (`.cs`), Kotlin (`.kt`), Swift (`.swift`), Scala (`.scala`), Dart (`.dart`), PHP (`.php`), Lua (`.lua`), R (`.r`), SQL (`.sql`), shell (`.sh` `.bash` `.zsh`), Haskell (`.hs`), Elixir (`.ex` `.exs`), Erlang (`.erl`), Clojure (`.clj` `.cljs`), CUE (`.cue`), Groovy (`.groovy`), HCL/Terraform (`.hcl` `.tf`), Julia (`.jl`), OCaml (`.ml`), Objective-C (`.m`), Perl (`.pl`), Protobuf (`.proto`), Zig (`.zig`) | lexical inventory: line-level declarations, no calls | not indexed |

YAML and other configuration files are not indexed: code-shaped patterns only
find false declarations in them. (`cochange` does pair configuration files
from Git history; see the [command reference](commands.md#cochange).)

Any language with a SCIP indexer can also be brought in through
[`import-scip`](scip.md).

## Relationships and resolutions

Relationship kinds are `call`, `import`, `route`, `implements`, `extends`,
`reference` (a function used as a value, or a package-level Go variable or
constant that a declaration uses) and `dispatch`. Hono review evidence also
records `route_driver` and `route_test`
(see [comparing revisions](comparing-revisions.md#review-evidence)).

Every relationship carries a resolution:

| Resolution | Meaning |
| --- | --- |
| `typed` | Resolved by the Go type checker. |
| `lexical` | Resolved from syntax evidence: a unique declaration reached through the same file or an explicit import. |
| `scip` | Imported from a SCIP index. |
| `module` | An import resolved to a repository file but not to a declaration. |
| `dynamic` | Interface or function-value dispatch; the target is unknown. |
| `unresolved` | Observed, target unknown. |

Unresolved and dynamic targets are never guessed. `neighbors`, `impact`,
`inspect trace-path` and `report` use only edges that have a target.
`health` shows how the call sites of an index divide among the resolutions.

## Go

After the per-file pass, every package of the repository's modules is type-checked
together with `go/types`, using the standard library of the Go toolchain that
built the binary for nothing but the type checker itself. Module packages are
imported from the analyzed source; the standard library and dependencies are
never loaded, so their types are unknown.

- **Which files.** Files are matched for the host platform without cgo.
  `testdata`, `_` and `.` directories, and directories with more than one
  package, are skipped. In-package and external tests are checked.
- **Nested modules.** A directory with its own `go.mod` defines a module.
  `go_types.modules` shows the import path for each discovered module. Without
  a workspace, duplicate module paths stay unresolved unless one is the root
  module, in which case the root wins. The syntax pass alone can resolve only
  imports of the root module.
- **Workspaces.** A repository-root `go.work` restricts type checking to
  modules named by relative `use` paths, including `use .` for the root.
  Single-line directives and grouped paths, including double-quoted paths,
  work. For example, if two local copies declare the same module, add only
  the copy you use and the modules that import it. Selecting both leaves
  their imports unresolved. Files in other modules keep local syntax
  evidence. Imports in a workspace require type evidence.
  Graph uses the checkout's configuration for indexing and each commit's
  own files for review and test selection. A local `go.work` ignored by Git
  therefore affects only the checkout. Graph honors `.traceignore` for
  these files. A present but excluded, symlinked or oversized workspace file
  selects no modules. Graph does not run the Go command, validate an entire
  workspace, follow absolute or external paths, consult `GOWORK`, or model
  dependency versions, `replace` directives or nested workspaces.
- **Typed calls.** A call resolves `typed` through variable and
  factory-return types, cross-file and import aliases, promoted methods and
  fields, and generic instantiations. Anything depending on an unknown type
  keeps its syntax result. Duplicate declarations, and test-file targets of
  non-test callers, are never targets.
- **Promoted methods.** A promoted method is typed only when the receiver and
  every type embedded at a shallower depth are fully known: of known type and
  underlying type, with a complete interface method set, and declared in a
  package whose directory holds no Go file the pass did not see (excluded by
  policy or `.gitignore`, symlinked, unreadable or unparsable). Only entry
  names are read for that check; `go_types.incomplete_packages` counts such
  packages.
- **`implements`.** Fully known module types that satisfy a module interface
  get `implements` edges. Interfaces whose method set involves unknown types
  are skipped, because unknown types compare identical.
- **`dispatch`.** An interface call through a static named interface, or a
  named interface field embedded on the selection path, gets `dispatch` edges
  to its possible non-test module implementations. Calls through unnamed
  interfaces or type parameters get none. At most 32 dispatch edges are
  recorded per interface call and 100,000 per repository.
- **Syntax evidence.** Unique package functions, module-local import calls
  and receivers taken from declarations, literals and local conversions
  (package-level types only) remain the result for files the pass does not
  check.
- **Closures & initializers.** Calls inside closures (func literals) are
  attributed to the enclosing function or method, and calls inside
  package-level variable initializers are attributed to that variable.
  References to functions and method values used as callbacks or handlers are
  recorded as `reference` edges, and so are the uses of package-level
  variables and constants that the type pass finds.
- **Routes.** HTTP routes registered with net/http or gorilla
  `HandleFunc`/`Handle` (Go 1.22 `"GET /path"` patterns give the method), and
  chi, gin and echo verb methods with a literal path, become `route` edges
  whose handler resolves like a call.
- **Positions.** Positions are physical lines even under `//line`
  directives, and blank identifiers are not symbols.
- **Bodyless declarations.** Valid bodyless Go declarations remain symbols
  without body traversal.

The pass has budgets, described in [indexing](indexing.md#limits): 32 MiB of
Go source per index, and a time budget after which remaining packages keep
their syntax evidence and the pass is finished by the next refresh. It never
loads packages from outside the repository.

Consequences worth knowing:

- Calls into the standard library and dependencies are `unresolved`, so
  `unresolved_calls` in `health` is large for ordinary Go code.
- Calls through dynamic function values, unnamed interfaces, or reflection
  stay `dynamic` or `unresolved`; calls inside Go closures are attributed to
  their enclosing function.
- Code behind other build tags, operating systems or cgo keeps syntax
  evidence only.

## TypeScript, JavaScript, Python, Rust and Java

These use declaration-aware lexical analysis of masked source: comments,
strings and JavaScript regular expression literals are blanked per language
before matching. It is not a type checker.

**Declarations.** Declarations get extents and containers, so source hashes
cover whole bodies (comments masked, whitespace collapsed, literals kept) and
calls are attributed to the innermost enclosing function. A
JavaScript/TypeScript line declares its first function even after statements
that end on it (`foo(function h() {}); export function h(a: any) { ... }`),
and a one-line overload signature takes the body of a sibling implementation
on its line.

Known limitation: these same-line checks count brackets in masked source, so
a regular expression the masking does not recognize, or template-literal or
JSX text holding `)` or `}`, can hide such a declaration or implementation.

**Imports** resolve to repository files:

- relative JavaScript/TypeScript specifiers, including `./x.js` for a
  `./x.ts` source, and explicit TypeScript path aliases;
- Python relative modules and unique absolute modules (`import a.b` binds the
  package `a`). An absolute import is read from the repository root, from a
  directory above the file, from a `src` directory beside one of those, or
  from any directory that holds a package of that name. A directory with an
  `__init__.py` is a package and not such a place, so `import logging` does
  not mean `app/logging.py`;
- Rust `crate::`/`self::`/`super::` paths and `mod` files;
- Java class files.

Dependency package imports stay unresolved unless an explicit alias points to
local source.

A generated JavaScript file can still import `./worker.ts`. For a relative
TypeScript path, both builds try `.ts`, `.tsx`, `.d.ts`, `.js` and `.jsx` in
that order. A `.tsx` import prefers `.tsx` and `.jsx` within their respective
pairs. The `.mts` and `.cts` families stay separate and can fall back to
`.mjs` and `.cjs` respectively. A declaration file or an excluded source
blocks fallback. This identifies a source relationship. It does not show
that a runtime can load the written path.

**Calls, route handlers and `extends`/`implements` references** resolve only
to exactly one declaration:

- a module-level declaration of the same file;
- an explicitly imported one;
- a member reached through a module binding or an imported or same-file type
  (static members; any member for Python classes);
- a statically bound member of the caller's Java class;
- a Java class of the same package.

JavaScript and TypeScript imports resolve under the exported name. For
example, `export { run as launch }` exposes `launch`, while `run` stays
local unless separately exported. The default analyzer also recognizes a
named default function or class and a simple `export default run;` ending
with a semicolon or the end of the file. It follows up to 16
forwards, including `export { default as start } from './worker'` and a
name imported and then exported through a local list. A namespace forward
such as `export * as jobs from './worker'` lets an importer call
`jobs.run()` if `run` is public. A file containing only
`export * from './worker'`, comments and whitespace passes through named
exports. A default export never passes through that star.

For several stars, or one mixed with other statements, the default analyzer
checks the explicit names of every source. It follows a name when exactly
one source exports it and the forwarding file has no explicit override.
Even a numeric constant can make a name ambiguous. This check is limited
to 16 stars and 512 export statements per file. It recognizes simple
named functions and classes, single semicolon-terminated integer constants
and individual named forwards. Unsupported exports, further stars inside
these sources and missing or excluded files stop this inference. The
single-statement wrapper rule above still supports chains.

Cycles, conflicting names and type-only bindings leave a runtime call
unresolved. Type-only imports still provide evidence for type relationships.
A computed default expression is unresolved.
CommonJS `exports.f = f` and shorthand `module.exports = { f }` still
provide named declarations.

Call sites include template substitutions, spread arguments and parameter
defaults, including flat object or array parameter defaults. An assignment
to a known parameter shadows an outer function of the same name. Hoisted
helpers can follow a line ending with a simple return statement.
Plain template text, comments and string contents are masked.
The default analyzer distinguishes inline TypeScript object return types
from function bodies and loop bindings from the functions they call.
The default analyzer can link a nested function declaration at a clear
statement boundary, including inside a loop or conditional block. Calls
before the declaration and in nested closures can see the function within
that block. Sibling blocks and callers after its closing brace cannot.
The name must be unique in the enclosing function and free of assignments
or shadowing. Function expressions remain unresolved.

A local declaration such as `const render = ...` can shadow a function
inside one caller. It does not change the module binding seen by another
caller. TypeScript constraints such as `T extends Key = Key` also leave
the value namespace intact. A plain assignment inside a closure can
still change the outer binding and prevents a confident link.

**What never resolves:** names bound as parameters or other locals of the caller
or an enclosing function, names a file both imports and declares, reassigned
module-level bindings, calls on `this`/`self` or on expressions, and names
inside Rust inline `mod` blocks (except `crate::` paths). A call directly on
`this`, `self`, `cls` or `super` is stored without a target, so that
[`unknown_calls`](commands.md#tests) counts it. A call on another expression
(`a.b.c()`, `f().g()`) is not stored at all.

**Routes.** Express/Hono-style `obj.method('/path', ..., handler)` calls and
FastAPI/Flask decorators become routes. An inline handler resolves only when
it delegates to a single call, optionally inside one middleware call.

### TypeScript path aliases

TypeScript and JavaScript imports use `compilerOptions.paths` from the
nearest `tsconfig.json` above the importing file. The resolver handles
comments, trailing commas, local relative `extends`, `baseUrl` for mapping
destinations, exact aliases and ordered fallback targets. A wildcard with a
longer prefix takes priority. When a mapping or target is ambiguous, excluded
or declaration-only, the call stays unresolved.

Config reads are limited to 64 KiB per file, 4 MiB per analysis and 16
inheritance levels. Package config inheritance is supported only when the
local config supplies both `paths` and `baseUrl` itself. TypeScript project
file lists, compiler resolution modes, bundler plugins and package entry
conditions are outside this lexical resolver's scope.

Committed comparisons use the config from each commit. In a working checkout,
editing only a config refreshes relation targets without reparsing unchanged
sources.

## Tests

[`trace-graph tests`](commands.md#tests) needs to know what a test runner
executes. It goes by the names and registrations that hold without reading a
runner's configuration:

| Language | What counts as a test |
| --- | --- |
| Go | `TestXxx`, `FuzzXxx` and `ExampleXxx` functions in `_test.go` files, and `Test` methods without parameters there (testify suites). Not `TestMain` and not benchmarks. What a package's `init` or `TestMain` runs is connected to all test files of that package. |
| Python | `test...` functions, and `test...` methods of `Test...` classes, in `test_*.py`, `*_test.py` and `tests.py`; `test...` methods of a class that descends from one named `...TestCase` in any file |
| JavaScript, TypeScript | `test`, `it` and `specify` in `.test.` and `.spec.` files, with their `describe`, `suite` and `context` groups: as globals (Jest, Mocha, Vitest with globals), or imported from `node:test`, `vitest`, `@jest/globals`, `bun:test`, `mocha`, `@playwright/test`, `ava`, `tape` or `tap`. `.only`, `.each`, `.for`, `.concurrent`, `.skipIf` and similar are followed; what a skipped or planned test calls does not count. |

Titles of JavaScript tests are read when the question is asked. They are never
stored in the index. A test imported from a file of the repository, such as a
Playwright fixture, is not recognized. Other languages have no test
recognition yet: their files can still be listed because of their names.

A function that is only stored, returned or registered does not count as run
by the code that does so: a command table, an HTTP handler, a decorator's
wrapper. The link is `dynamic` then. A function passed to an ordinary call,
like a callback of `sort.Slice`, counts as run.

## Lexical inventory

The remaining languages of the default build get a line-level inventory. A
line is a declaration when, after comments are masked, it starts with one of
a fixed set of forms: `func`, `function`, `def`, `fn`, `fun`, `class`,
`interface`, `enum`, `struct`, `trait`, `object`, `protocol`, `type`,
`module`, `defmodule`, `defn`, `val`, `var`, or an arrow-function assignment.
The symbol's signature is that line and its source hash covers only that
line. No calls or other relationships are recorded.

Declarations written without those keywords are not found. For example, C and
C++ functions, SQL statements, Terraform blocks and shell functions in the
`name() { ... }` form produce no symbols; a C file contributes its structs
and enums only.

Go files that fail to parse fall back to this inventory.

## The Tree-sitter build

Built with `-tags treesitter` (see [installation](install.md#the-tree-sitter-build)).

- Declarations are named from an explicit per-grammar list of node kinds:
  functions, methods, classes, interfaces, enums, type specifications, Rust
  items, C/C++ function definitions and function-like macros, and Ruby
  methods.
- Calls are reported as observed, with unresolved targets, attributed to the
  enclosing declaration.
- Imports and routes are the same as in the default build, taken from the
  shared lexical extractor. Tree-sitter symbols are not import or handler
  targets, except decorated Python route functions.
- There is no Go type pass, so there are no `typed`, `implements` or
  `dispatch` edges.

## Same-line declarations

Two same-named declarations on one line (typical of minified or macro-heavy
code) share a file/name/line identity. Instead of failing the whole index,
the first is kept and later ones are dropped together with their content,
receivers and relationships, and the file gets a recorded warning. Two
exceptions: a TypeScript overload signature yields to a sibling
implementation, and a named function expression yields to a later
declaration.

`analyze` prints the warning to stderr, `refresh` lists it in
`file_warnings`, and `health` reports `files_with_warnings` and up to 20
`file_warnings`. The file's Go code stays out of the type pass (its package
counts as incomplete) until its content changes. Revision comparisons still
refuse such files.
