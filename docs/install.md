# Installation

`trace-graph` is one executable with no configuration file and no background
service. There are two ways to get it: the coordinated Trace bundle, or a
build from a clone.

## The Trace bundle

The bundle contains `trace`, `trace-brain` and `trace-graph`, built together
and stamped with one version. It is published for macOS and Linux on amd64 and
arm64 (`.tar.gz`), with preview Windows zip bundles on amd64 and arm64.

```sh
curl -fsSL https://usetrace.si/install.sh | sh
export PATH="$HOME/.local/bin:$PATH"
trace-graph version
```

Or install the coordinated bundle via Homebrew:

```sh
brew tap UseTrace-SI/tap
brew install trace
trace-graph version
```

To read the script before running it, download it first, or open
<https://usetrace.si/install.txt>, which serves the same source as text:

```sh
curl -fsSL https://usetrace.si/install.sh -o install.sh
sh install.sh --help
sh install.sh
```

What the installer does:

1. Checks for the standard tools it needs (`curl`, `tar`, `awk`, `install`
   and similar) and for either `shasum` or `sha256sum`.
2. Detects the operating system and CPU and refuses anything other than macOS
   or Linux on amd64 or arm64.
3. Downloads `trace_<version>_<os>_<arch>.tar.gz` and `checksums.txt` over
   HTTPS and verifies the archive's SHA-256 checksum. On a mismatch it stops
   and leaves an existing installation unchanged.
4. Installs `trace`, the `trc` alias, `trace-brain` and `trace-graph` into the
   install directory. If the bundle lacks a companion, it stops before
   changing anything; if a later step fails, it restores the previous
   binaries.

It does not use sudo for the default directory and does not edit shell
profiles; it prints the `export PATH=...` line when the install directory is
not on your `PATH`.

### Installer options

| Option | Environment variable | Default | Meaning |
| --- | --- | --- | --- |
| `--version VERSION` | `TRACE_VERSION` | the version the site serves | Install a specific bundle, for example `v0.0.3`. |
| `--install-dir DIRECTORY` | `TRACE_INSTALL_DIR` | `~/.local/bin` | Where the binaries go. |
| | `TRACE_REQUIRE_COMPANIONS` | `1` for the hosted installer | `1` installs `trace-brain` and `trace-graph` with `trace`; `0` installs only `trace` and `trc`. |
| `-h`, `--help` | | | Show usage. |

Pass options through the pipe with `sh -s --`:

```sh
curl -fsSL https://usetrace.si/install.sh | sh -s -- --version v0.0.3 --install-dir "$HOME/bin"
```

Run `"$HOME/bin/trace-graph" version` to verify the installed copy. For this
example, the expected output is `trace-graph 0.0.3`. Running an unqualified
`trace-graph` can select a different installation earlier on your `PATH`.

### Downloading a bundle by hand

Bundles are named `trace_<version>_<os>_<arch>.tar.gz` and sit next to a
`checksums.txt` under `https://usetrace.si/downloads/v<version>/`. `<os>` is
`darwin` or `linux`; `<arch>` is `amd64` or `arm64`.

```sh
VERSION=0.0.3 OS=linux ARCH=amd64
curl -fsSLO "https://usetrace.si/downloads/v$VERSION/trace_${VERSION}_${OS}_${ARCH}.tar.gz"
curl -fsSLO "https://usetrace.si/downloads/v$VERSION/checksums.txt"
sha256sum --check --ignore-missing checksums.txt   # macOS: shasum -a 256 --check --ignore-missing checksums.txt
tar -xzf "trace_${VERSION}_${OS}_${ARCH}.tar.gz" trace-graph
./trace-graph version
```

The archive also holds `trace`, `trace-brain` and a `stack.json` describing
the build.

### Windows

0.0.3 publishes `trace_0.0.3_windows_amd64.zip` and
`trace_0.0.3_windows_arm64.zip`, each containing `trace-graph.exe` alongside
`trace.exe` and `trace-brain.exe`, and the hosted PowerShell installer installs
all three:

```powershell
irm https://usetrace.si/install.ps1 | iex
```

Windows remains a preview. CI runs the full package test suite and CLI smoke
tests on `windows-latest` (`windows/amd64`) and cross-compiles both
`windows/amd64` and `windows/arm64`, though live agent workflows on Windows are
less verified than on Linux and macOS. Windows has no inode change time, so
every refresh there reads and hashes every source file instead of skipping
unchanged ones by their stat key.

## Building from a clone

Requirements: Go 1.26 or newer, and `git` at run time for Git checkouts. The
module's `toolchain` directive selects Go 1.27.5; with the default
`GOTOOLCHAIN=auto` the `go` command downloads that toolchain when the local
one is older. CI and the bundle build use Go 1.27.5.

```sh
git clone https://github.com/UseTrace-SI/trace-graph.git
cd trace-graph
go build -o trace-graph ./cmd/trace-graph
./trace-graph version          # trace-graph dev
```

Do not use `go install github.com/UseTrace-SI/...@latest`; build from a clone
at the commit or tag you want.

The default build is pure Go, so it also builds with cgo disabled and
cross-compiles without a C toolchain:

```sh
CGO_ENABLED=0 go build -o trace-graph ./cmd/trace-graph
GOOS=linux GOARCH=arm64 CGO_ENABLED=0 go build -o trace-graph-linux-arm64 ./cmd/trace-graph
```

To stamp a version the way the bundle build does:

```sh
go build -trimpath \
  -ldflags "-s -w -X github.com/UseTrace-SI/trace-graph/internal/cli.Version=0.0.3" \
  -o trace-graph ./cmd/trace-graph
./trace-graph version          # trace-graph 0.0.3
```

Platform coverage:

| Platform | Tests in CI | Cross-compile check in CI | In the bundle |
| --- | --- | --- | --- |
| linux/amd64 (`ubuntu-latest` runner) | yes | built natively | yes |
| darwin/arm64 (`macos-latest` runner) | yes | built natively, and cross-compiled | yes |
| linux/arm64, darwin/amd64 | no | yes | yes |
| windows/amd64 (`windows-latest` runner) | yes | yes | yes (preview) |
| windows/arm64 | no | yes | yes (preview) |

## The Tree-sitter build

```sh
CGO_ENABLED=1 go build -tags treesitter -o trace-graph ./cmd/trace-graph
./trace-graph capabilities     # "analyzer": "treesitter-v12"
```

This build links the Tree-sitter runtime and nine grammars (Go, Python,
JavaScript, TypeScript and TSX, Rust, Java, C, C++, Ruby), which are C code.
It therefore needs cgo and a C compiler; with `CGO_ENABLED=0` the build fails
with `build constraints exclude all Go files`. Cross-compiling it needs a C
cross-compiler for the target.

The build tag swaps the analyzer; it does not add to the default one:

- It indexes only the nine grammar languages. The other languages of the
  default build are not indexed.
- Declarations come from grammar nodes, from an explicit per-grammar list.
- Calls are recorded as observed with `unresolved` targets. There is no Go
  type pass (`health` reports `go_types.status: "disabled"` with reason
  `tree_sitter_build`), so `neighbors`, `impact`, `inspect trace-path` and
  `inspect dead-code` have no call edges to work with.
- Imports and HTTP routes for TypeScript, JavaScript, Python, Rust and Java
  still come from the shared lexical extractor and resolve to repository
  files.

Use it when grammar-accurate declarations in C, C++ or Ruby matter more than
call resolution. [Languages and precision](languages.md) compares the two
analyzers language by language.

An index remembers which analyzer wrote it. Running the other build on the
same database re-analyzes every file once, and `changes` refuses a snapshot
written by the other analyzer.

## Shell completion

```sh
trace-graph completion bash        # also: zsh, fish, powershell
```

Each subcommand's `--help` explains how to load the script, for example
`source <(trace-graph completion bash)` for the current bash session.

## Upgrading

Re-run the installer, or rebuild from the new commit. If the Trace daemon is
running, restart it afterwards so it picks up the new executable.

Existing indexes are upgraded in place the next time `analyze` or `refresh`
runs. A new analyzer version re-analyzes every file once; the previous index
stays readable until that refresh succeeds. See
[indexing](indexing.md#schema-and-analyzer-upgrades).

## Uninstalling

Delete the executable (`rm ~/.local/bin/trace-graph` for the default
installer location) and the index directories it created: `.trace-graph/` in
repositories indexed standalone, or `.trace/graph/` in Trace projects.
`trace-graph` keeps no other state: no configuration file, no cache outside
those directories and nothing in your home directory.
