package graph

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/UseTrace-SI/trace-graph/internal/store"
)

func TestCompanionIndexExcludesIgnoredAndPrivateState(t *testing.T) {
	root := t.TempDir()
	if out, err := exec.Command("git", "-C", root, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %s %v", out, err)
	}
	files := map[string]string{
		".gitignore":             "build/\n",
		"main.go":                "package p\nfunc Public() {}\n",
		"build/generated.go":     "package p\nfunc Generated() {}\n",
		".trace-brain/secret.go": "package p\nfunc PrivateBrain() {}\n",
		".trace-graph/secret.go": "package p\nfunc PrivateGraph() {}\n",
		".env.go":                "package p\nfunc SecretEnv() {}\n",
	}
	for rel, content := range files {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := exec.Command("git", "-C", root, "add", "-f", ".trace-brain/secret.go", ".env.go").CombinedOutput(); err != nil {
		t.Fatalf("git add: %s %v", out, err)
	}
	db, err := store.Open(filepath.Join(t.TempDir(), "graph.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := AnalyzeRepo(root, db); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow("SELECT COUNT(*) FROM symbols").Scan(&n); err != nil || n != 1 {
		t.Fatalf("private or generated sources indexed: %d %v", n, err)
	}
	if err := os.WriteFile(filepath.Join(root, ".gitignore"), []byte("build/\nmain.go\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := AnalyzeRepo(root, db); err != nil {
		t.Fatal(err)
	}
	if err := db.QueryRow("SELECT COUNT(*) FROM symbols").Scan(&n); err != nil || n != 0 {
		t.Fatalf("newly ignored source remained indexed: %d %v", n, err)
	}
}

func TestProjectExclusionsRemoveDerivedSymbols(t *testing.T) {
	root := t.TempDir()
	for name, content := range map[string]string{"keep.go": "package p\nfunc Keep(){}\n", "private.go": "package p\nfunc Private(){}\n"} {
		if err := os.WriteFile(filepath.Join(root, name), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	db, err := store.Open(filepath.Join(t.TempDir(), "graph.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := AnalyzeRepo(root, db); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, ".traceignore"), []byte("private.go\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := AnalyzeRepo(root, db); err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow("SELECT count(*) FROM symbols WHERE name='Private'").Scan(&n); err != nil || n != 0 {
		t.Fatalf("excluded code still indexed: %d %v", n, err)
	}
	if err := db.QueryRow("SELECT count(*) FROM symbols WHERE name='Keep'").Scan(&n); err != nil || n != 1 {
		t.Fatalf("unrelated code removed: %d %v", n, err)
	}
}

// A directory without Git has no .gitignore, so build output, virtual
// environments and minified bundles are excluded by name. A Git checkout
// keeps indexing a tracked build/ directory.
func TestNonGitDirectoryExcludesBuildOutput(t *testing.T) {
	files := map[string]string{
		"main.go":                     "package p\nfunc Keep(){}\n",
		"package.json":                "{}\n",
		"src/app.js":                  "function app(){}\n",
		"dist/bundle.js":              "function bundled(){}\n",
		"build/gen.go":                "package p\nfunc Built(){}\n",
		"target/gen.rs":               "fn built(){}\n",
		".venv/lib/site.py":           "def venv():\n    pass\n",
		"web/node_modules/m/index.js": "function dep(){}\n",
		"web/vendor.min.js":           "function minified(){}\n",
		"pkg/builder/b.go":            "package builder\nfunc Builder(){}\n",
		// Deeper directories with those names are packages (go/build,
		// cmd/dist) unless a build manifest sits beside them.
		"internal/build/b.go":   "package build\nfunc InternalBuild(){}\n",
		"cmd/dist/d.go":         "package main\nfunc CmdDist(){}\n",
		"cmd/target/t.go":       "package target\nfunc CmdTarget(){}\n",
		"web/package.json":      "{}\n",
		"web/dist/app.js":       "function webDist(){}\n",
		"crate/Cargo.toml":      "[package]\n",
		"crate/target/gen.rs":   "fn crate_target(){}\n",
		"py/sub/.venv/lib/x.py": "def nested_venv():\n    pass\n",
	}
	write := func(root string) {
		for rel, content := range files {
			p := filepath.Join(root, rel)
			if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
				t.Fatal(err)
			}
			if err := os.WriteFile(p, []byte(content), 0600); err != nil {
				t.Fatal(err)
			}
		}
	}
	names := func(root string) []string {
		db, err := store.Open(filepath.Join(t.TempDir(), "graph.db"))
		if err != nil {
			t.Fatal(err)
		}
		defer db.Close()
		if _, err := AnalyzeRepo(root, db); err != nil {
			t.Fatal(err)
		}
		rows, err := db.Query("SELECT name FROM symbols ORDER BY name")
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var got []string
		for rows.Next() {
			var name string
			if err := rows.Scan(&name); err != nil {
				t.Fatal(err)
			}
			got = append(got, name)
		}
		return got
	}
	plain := t.TempDir()
	write(plain)
	if got := strings.Join(names(plain), ","); got != "Builder,CmdDist,CmdTarget,InternalBuild,Keep,app" {
		t.Fatalf("non-Git directory indexed build output: %s", got)
	}
	checkout := t.TempDir()
	write(checkout)
	if out, err := exec.Command("git", "-C", checkout, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %s %v", out, err)
	}
	if got := strings.Join(names(checkout), ","); !strings.Contains(got, "Built") {
		t.Fatalf("Git checkout lost an unignored build/ source: %s", got)
	}
}

// Without a build manifest beside them, dist/, build/ and target/ are
// packages, as in GOROOT/src/cmd (a Go module whose dist/ is cmd/dist).
func TestNonGitDirectoryWithoutManifestKeepsDistPackages(t *testing.T) {
	root := t.TempDir()
	for rel, content := range map[string]string{
		"go.mod":        "module cmd\n",
		"dist/main.go":  "package main\nfunc DistMain(){}\n",
		"build/b.go":    "package build\nfunc BuildPkg(){}\n",
		"vendor.min.js": "function minified(){}\n",
	} {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	db, err := store.Open(filepath.Join(t.TempDir(), "graph.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := AnalyzeRepo(root, db); err != nil {
		t.Fatal(err)
	}
	var names []string
	rows, err := db.Query("SELECT name FROM symbols ORDER BY name")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	if got := strings.Join(names, ","); got != "BuildPkg,DistMain" {
		t.Fatalf("symbols: %s", got)
	}
}

// cochange lists paths, so it must never name credential files the Trace
// CLI classifies as secrets; neither may indexing.
func TestCochangeFileExcludesSecretPaths(t *testing.T) {
	for _, rel := range []string{
		"credentials.json", "config/Credentials.JSON", "deploy/service-account-prod.json",
		"kubeconfig", "ops/kubeconfig.yaml", "ops/kubeconfig.yml", "ops/prod.kubeconfig",
		".kube/config", "home/.docker/config.json", "infra/terraform.tfstate", "infra/terraform.tfstate.backup",
		"certs/client.p12", "certs/client.pfx", "android/release.jks", "android/app.keystore",
		".npmrc", "pkg/.pypirc", ".netrc", "_netrc", ".git-credentials", ".pgpass",
		".aws/config", "x/.ssh/known_hosts", ".env.yaml", "keys/id_ed25519.pub", "tls/server.pem",
	} {
		if CochangeFile(rel) {
			t.Errorf("secret path paired: %s", rel)
		}
		if !excludedSource(rel) {
			t.Errorf("secret path not excluded: %s", rel)
		}
	}
	for _, rel := range []string{
		"deploy.yaml", "pkg/kubeconfig/loader.go", "config.json", "docker/config.json.go",
		"infra/main.tf", "Dockerfile", "Makefile", "service.json", "internal/credentials/store.go",
	} {
		if !CochangeFile(rel) {
			t.Errorf("ordinary path not paired: %s", rel)
		}
	}
	for _, rel := range []string{"infra/prod.tfvars", "package-lock.json", "web/pnpm-lock.yaml", "src/packages.lock.json", "conda-lock.yml", "yarn.lock", "go.sum", "infra/.terraform.lock.hcl", ".pnp.cjs", ".pnp.loader.mjs"} {
		if CochangeFile(rel) {
			t.Errorf("tfvars or lockfile paired: %s", rel)
		}
	}
}

// Agents' hook and MCP configuration, which the Trace CLI never captures
// (internal/manifest protectedFolded), is matched at the root like the CLI
// does; Yarn's Plug'n'Play data and vendored releases are generated or
// third-party and never paired or indexed.
func TestCochangeFileExcludesAgentConfigAndYarnState(t *testing.T) {
	for _, rel := range []string{
		".mcp.json", ".MCP.json", ".claude/settings.local.json", ".Claude/settings.local.json", ".cursor/hooks.json",
		".CURSOR/hooks.json", ".gemini/settings.json", ".agents/hooks.json", `.claude\settings.local.json`, "./.mcp.json",
		".pnp.data.json", "web/.pnp.data.json", ".yarn/releases/yarn-4.5.0.cjs", "web/.Yarn/Releases/yarn-3.6.4.cjs",
	} {
		if CochangeFile(rel) {
			t.Errorf("paired: %s", rel)
		}
	}
	for _, rel := range []string{".pnp.data.json", ".yarn/releases/yarn-4.5.0.cjs", "web/.yarn/releases/yarn.js"} {
		if !excludedSource(rel) {
			t.Errorf("not excluded from indexing: %s", rel)
		}
	}
	for _, rel := range []string{
		"pkg/.mcp.json", "mcp.json", ".claude/settings.json", ".cursor/rules.json", "docs/.gemini/settings.json",
		".yarn/plugins.json", "releases/notes.yaml", "src/yarn/releases.ts", "web/pnp.data.json",
	} {
		if !CochangeFile(rel) {
			t.Errorf("not paired: %s", rel)
		}
	}
}

func TestCochangeFilterHonorsTraceignore(t *testing.T) {
	root := t.TempDir()
	if err := os.WriteFile(filepath.Join(root, ".traceignore"), []byte("private/\n*.secret.yaml\n"), 0600); err != nil {
		t.Fatal(err)
	}
	pairable, err := CochangeFilter(root)
	if err != nil {
		t.Fatal(err)
	}
	for rel, want := range map[string]bool{"a.go": true, "deploy.yaml": true, "private/a.go": false, "ops/db.secret.yaml": false} {
		if got := pairable(rel); got != want {
			t.Errorf("%s: %v, want %v", rel, got, want)
		}
	}
}

// Indexing used to match exclusions case-sensitively while cochange and
// revisions lowercased first, so .SSH/helper.go or .Env.Production.ts were
// indexed. excludedSource folds paths itself, like the Trace CLI.
func TestExcludedSourceFoldsPaths(t *testing.T) {
	for _, rel := range []string{
		".SSH/helper.go", "ID_RSA_tools/x.go", "Keys.PEM/x.go", ".Aws/creds.py", ".Env.Production.ts",
		`.ssh\helper.go`, `sub\.AWS\x.py`, "./.ssh/helper.go", ".s\u200dsh/x.go",
		"\u202e.env.ts", "cred\ufeffentials.json", "NODE_MODULES/x/index.js", "./Vendor/x.go",
	} {
		if !excludedSource(rel) {
			t.Errorf("not excluded: %q", rel)
		}
	}
	for _, rel := range []string{".pnp.cjs", "web/.pnp.loader.mjs"} {
		if !excludedSource(rel) {
			t.Errorf("Plug'n'Play loader not excluded: %q", rel)
		}
	}
	for _, rel := range []string{"ssh/helper.go", "pkg/keys/x.go", "envoy/x.go", "cmd/main.go", "src/pnp.cjs"} {
		if excludedSource(rel) {
			t.Errorf("excluded: %q", rel)
		}
	}
	root := t.TempDir()
	for _, rel := range []string{".SSH/helper.go", "ID_RSA_tools/x.go", "Keys.PEM/x.go", ".Aws/creds.py", ".Env.Production.ts", "keep.go"} {
		p := filepath.Join(root, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte("package p\nfunc F(){}\n"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	db, err := store.Open(filepath.Join(t.TempDir(), "graph.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := AnalyzeRepo(root, db); err != nil {
		t.Fatal(err)
	}
	var files []string
	rows, err := db.Query("SELECT path FROM file_cache_v2 ORDER BY path")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			t.Fatal(err)
		}
		files = append(files, p)
	}
	if strings.Join(files, ",") != "keep.go" {
		t.Fatalf("indexed %v", files)
	}
}

func TestSubdirectoryRepoHonorsGitignoreAndRootTraceignore(t *testing.T) {
	top, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if out, err := exec.Command("git", "-C", top, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %s %v", out, err)
	}
	files := map[string]string{
		".gitignore":              "*.gen.go\nignored_dir/\n",
		".traceignore":            "sub/secret_root.go\n*.hidden.go\n",
		"other.go":                "package top\nfunc OutsideSub() {}\n",
		"sub/.traceignore":        "secret_sub.go\n",
		"sub/keep.go":             "package sub\nfunc Keep() {}\n",
		"sub/skip.gen.go":         "package sub\nfunc Generated() {}\n",
		"sub/ignored_dir/skip.go": "package skip\nfunc IgnoredDir() {}\n",
		"sub/secret_root.go":      "package sub\nfunc SecretRoot() {}\n",
		"sub/nested/a.hidden.go":  "package nested\nfunc HiddenByRoot() {}\n",
		"sub/secret_sub.go":       "package sub\nfunc SecretSub() {}\n",
	}
	for rel, content := range files {
		p := filepath.Join(top, rel)
		if err := os.MkdirAll(filepath.Dir(p), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(p, []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
	}
	db, err := store.Open(filepath.Join(t.TempDir(), "graph.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	sub := filepath.Join(top, "sub")
	if _, err := AnalyzeRepo(sub, db); err != nil {
		t.Fatalf("AnalyzeRepo(sub): %v", err)
	}
	rows, err := db.Query("SELECT name FROM symbols ORDER BY name")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var names []string
	for rows.Next() {
		var name string
		if err := rows.Scan(&name); err != nil {
			t.Fatal(err)
		}
		names = append(names, name)
	}
	if got := strings.Join(names, ","); got != "Keep" {
		t.Fatalf("subdirectory indexing leaked ignored/excluded symbols: got %q, want %q", got, "Keep")
	}
}

func TestTraceignoreSlashNormalization(t *testing.T) {
	ignored, err := parseProjectExclusions([]byte("secret/\n*.gen.go\nsub/only.go\n"))
	if err != nil {
		t.Fatal(err)
	}
	for _, p := range []string{
		filepath.Join("secret", "a.go"),
		filepath.Join("pkg", "foo.gen.go"),
		filepath.Join("sub", "only.go"),
	} {
		if !ignored(p) {
			t.Errorf("expected %q to be excluded by .traceignore", p)
		}
	}
	if ignored(filepath.Join("pkg", "keep.go")) {
		t.Error("unexpectedly excluded pkg/keep.go")
	}
}

func TestGitMergeConflictDeduplicatesPathsInAnalyzeAndFreshness(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) (string, error) {
		cmd := exec.Command("git", append([]string{"-C", root}, args...)...)
		cmd.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.invalid",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.invalid",
		)
		out, err := cmd.CombinedOutput()
		return string(out), err
	}
	mustGit := func(args ...string) {
		t.Helper()
		if out, err := git(args...); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	mustGit("init", "-q")
	mustGit("checkout", "-q", "-b", "main")
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/conflict\n\ngo 1.26\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\n\nfunc Helper() {}\nfunc Entry() { Helper() }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	mustGit("add", "go.mod", "main.go")
	mustGit("commit", "-qm", "base")

	mustGit("checkout", "-q", "-b", "branch")
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\n\nfunc Helper() { _ = 1 }\nfunc Entry() { Helper() }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	mustGit("add", "main.go")
	mustGit("commit", "-qm", "branch edit")

	mustGit("checkout", "-q", "main")
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\n\nfunc Helper() { _ = 2 }\nfunc Entry() { Helper() }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	mustGit("add", "main.go")
	mustGit("commit", "-qm", "main edit")

	// Trigger a merge conflict so git ls-files emits main.go three times (stages 1, 2, 3).
	if _, err := git("merge", "branch"); err == nil {
		t.Fatal("expected merge conflict")
	}
	// Resolve working-tree file without staging yet so the index stays unmerged.
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\n\nfunc Helper() { _ = 3 }\nfunc Entry() { Helper() }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	lsOut, err := git("ls-files", "-z", "--cached")
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(lsOut, "main.go\x00") < 2 {
		t.Fatalf("expected duplicate ls-files entries during merge conflict, got %q", lsOut)
	}

	db, err := store.Open(filepath.Join(t.TempDir(), "graph.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	report, err := AnalyzeRepoReport(context.Background(), root, db)
	if err != nil {
		t.Fatalf("AnalyzeRepoReport during merge conflict: %v", err)
	}
	if report.Files != 1 || len(report.Warnings) != 0 {
		t.Fatalf("unexpected report during merge conflict: %+v", report)
	}
	if goTypesEnabled {
		var typedCalls int
		if err := db.QueryRow("SELECT count(*) FROM relation_targets t JOIN relations r ON r.id=t.relation_id WHERE r.repo=? AND t.resolution='typed'", root).Scan(&typedCalls); err != nil || typedCalls != 1 {
			t.Fatalf("expected Go type pass to resolve Entry->Helper cleanly during merge conflict, got typedCalls=%d err=%v", typedCalls, err)
		}
	}

	fresh, err := CheckFreshness(context.Background(), root, db)
	if err != nil {
		t.Fatalf("CheckFreshness during merge conflict: %v", err)
	}
	if fresh.State != FreshnessFresh {
		t.Fatalf("expected fresh immediately after analyze, got %+v", fresh)
	}
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package main\n\nfunc Helper() { _ = 4 }\nfunc Entry() { Helper() }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	fresh, err = CheckFreshness(context.Background(), root, db)
	if err != nil {
		t.Fatalf("CheckFreshness after edit during merge conflict: %v", err)
	}
	if fresh.State != FreshnessStale || fresh.Changed != 1 || strings.Join(fresh.Paths, ",") != "main.go" {
		t.Fatalf("duplicate paths leaked into freshness: %+v", fresh)
	}
}

func TestNonGitWalkIgnoresNonSourcesForSourceLimitAndEnforcesWalkEntryCap(t *testing.T) {
	origSources, origEntries := maxNonGitSourceFiles, maxNonGitWalkEntries
	t.Cleanup(func() {
		maxNonGitSourceFiles, maxNonGitWalkEntries = origSources, origEntries
	})
	maxNonGitSourceFiles = 3
	maxNonGitWalkEntries = 50

	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package p\nfunc A() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// Create more non-source files than maxNonGitSourceFiles; they must not
	// count toward the source file limit.
	for i := 0; i < 10; i++ {
		if err := os.WriteFile(filepath.Join(root, fmt.Sprintf("asset-%02d.png", i)), []byte("img"), 0600); err != nil {
			t.Fatal(err)
		}
	}
	db, err := store.Open(filepath.Join(t.TempDir(), "graph.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := AnalyzeRepo(root, db); err != nil {
		t.Fatalf("non-source files tripped source limit: %v", err)
	}

	// Exceeding the separate walk-entry safety cap must still fail cleanly.
	maxNonGitWalkEntries = 5
	if _, err := AnalyzeRepo(root, db); err == nil || !strings.Contains(err.Error(), "directory entries") {
		t.Fatalf("expected walk-entry cap error, got %v", err)
	}
}
