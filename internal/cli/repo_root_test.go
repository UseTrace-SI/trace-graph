package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
)

// A run from a subdirectory used to index only that subdirectory into a
// second index there, and the index showed up in "git status".
func TestIndexResolvesFromRepositoryRootAndStaysOutOfGit(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	t.Setenv(dbEnv, "")
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	compareTestGit(t, root, "init", "-q")
	sub := filepath.Join(root, "sub", "deeper")
	if err := os.MkdirAll(sub, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "top.go"), []byte("package top\n\nfunc TopLevel() {}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "inner.go"), []byte("package deeper\n\nfunc Inner() {}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	compareTestGit(t, root, "add", "-A")
	compareTestGit(t, root, "commit", "-qm", "init")

	t.Chdir(sub)
	runRoot(t, "refresh")
	if _, err := os.Stat(filepath.Join(sub, ".trace-graph")); !os.IsNotExist(err) {
		t.Fatalf("refresh from a subdirectory created a second index: %v", err)
	}
	if _, err := os.Stat(filepath.Join(root, ".trace-graph", "graph.db")); err != nil {
		t.Fatalf("index not at the repository root: %v", err)
	}

	t.Chdir(root)
	var list symbolList
	if err := json.Unmarshal([]byte(runRoot(t, "query", "--json", "TopLevel")), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Symbols) != 1 || list.Repo != root {
		t.Fatalf("root query did not use the shared index: %+v", list)
	}
	if err := json.Unmarshal([]byte(runRoot(t, "query", "--json", "Inner")), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Symbols) != 1 || list.Symbols[0].File != "sub/deeper/inner.go" {
		t.Fatalf("subdirectory symbols missing from the root index: %+v", list)
	}

	status := exec.Command("git", "-C", root, "status", "--porcelain", "--untracked-files=all")
	out, err := status.Output()
	if err != nil {
		t.Fatal(err)
	}
	if strings.TrimSpace(string(out)) != "" {
		t.Fatalf("index files visible to git:\n%s", out)
	}
	exclude, err := os.ReadFile(filepath.Join(root, ".git", "info", "exclude"))
	if err != nil {
		t.Fatal(err)
	}
	if strings.Count(string(exclude), "/.trace-graph/\n") != 1 {
		t.Fatalf("exclude entry missing: %q", exclude)
	}
	// A second refresh does not duplicate the entry.
	runRoot(t, "refresh")
	if again, _ := os.ReadFile(filepath.Join(root, ".git", "info", "exclude")); !bytes.Equal(again, exclude) {
		t.Fatalf("exclude rewritten: %q", again)
	}
}

func TestIndexLocationOverrides(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	compareTestGit(t, root, "init", "-q")
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package a\n\nfunc A() {}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	t.Chdir(root)

	// TRACE_GRAPH_DB places the index when --db is absent.
	envDB := filepath.Join(t.TempDir(), "env.db")
	t.Setenv(dbEnv, envDB)
	runRoot(t, "refresh")
	if _, err := os.Stat(envDB); err != nil {
		t.Fatalf("%s ignored: %v", dbEnv, err)
	}
	// --db wins over the environment; a custom file inside the tree is
	// excluded with its SQLite sidecars, not its whole directory.
	runRoot(t, "--db", filepath.Join(root, "state", "my index.db"), "refresh")
	exclude, err := os.ReadFile(filepath.Join(root, ".git", "info", "exclude"))
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(exclude), "/state/my index.db\n/state/my index.db-*\n") {
		t.Fatalf("custom index exclusion: %q", exclude)
	}
	if out, err := exec.Command("git", "-C", root, "status", "--porcelain", "--untracked-files=all").Output(); err != nil || strings.TrimSpace(string(out)) != "?? a.go" {
		t.Fatalf("git status: %v %q", err, out)
	}

	// An explicit --repo is used as given, even when it is a subdirectory.
	sub := filepath.Join(root, "pkg")
	if err := os.MkdirAll(sub, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(sub, "b.go"), []byte("package pkg\n\nfunc B() {}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	subDB := filepath.Join(t.TempDir(), "sub.db")
	runRoot(t, "--repo", sub, "--db", subDB, "refresh")
	var list symbolList
	if err := json.Unmarshal([]byte(runRoot(t, "--repo", sub, "--db", subDB, "symbols", "--json")), &list); err != nil {
		t.Fatal(err)
	}
	if list.Repo != sub || len(list.Symbols) != 1 || list.Symbols[0].File != "b.go" {
		t.Fatalf("explicit --repo subdirectory: %+v", list)
	}
}

func TestEscapeGitPattern(t *testing.T) {
	for in, want := range map[string]string{
		"a/b.db":     "a/b.db",
		"#x/[y]*.db": `\#x/\[y]\*.db`,
		"!x ":        `\!x\ `,
	} {
		if got := escapeGitPattern(in); got != want {
			t.Fatalf("escapeGitPattern(%q) = %q, want %q", in, got, want)
		}
	}
}
