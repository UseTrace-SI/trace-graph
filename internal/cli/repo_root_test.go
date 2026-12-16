package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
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

func TestExcludeIndexFromGitRejectsSymlinksAndUntrustedGitDir(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}

	// 1. Symlinked .git/info/exclude pointing outside .git must be refused.
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	compareTestGit(t, root, "init", "-q")
	victim := filepath.Join(t.TempDir(), "victim.txt")
	if err := os.WriteFile(victim, []byte("untouched\n"), 0600); err != nil {
		t.Fatal(err)
	}
	excludePath := filepath.Join(root, ".git", "info", "exclude")
	_ = os.Remove(excludePath)
	if err := os.Symlink(victim, excludePath); err != nil {
		t.Skipf("symlinks unavailable: %v", err)
	}
	db := filepath.Join(root, ".trace-graph", "graph.db")
	if err := excludeIndexFromGit(context.Background(), root, db); err == nil {
		t.Fatal("expected error for symlinked .git/info/exclude")
	}
	if got, _ := os.ReadFile(victim); string(got) != "untouched\n" {
		t.Fatalf("symlinked exclude modified victim file: %q", got)
	}

	// 2. Intra-.git symlink (.git/info/exclude -> ../config) must also be refused.
	_ = os.Remove(excludePath)
	cfgBefore, err := os.ReadFile(filepath.Join(root, ".git", "config"))
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink("../config", excludePath); err != nil {
		t.Fatal(err)
	}
	if err := excludeIndexFromGit(context.Background(), root, db); err == nil {
		t.Fatal("expected error for intra-.git symlinked exclude")
	}
	if cfgAfter, _ := os.ReadFile(filepath.Join(root, ".git", "config")); !bytes.Equal(cfgBefore, cfgAfter) {
		t.Fatalf("intra-.git symlink modified .git/config")
	}

	// 3. Symlinked .git/info directory must be refused.
	infoDir := filepath.Join(root, ".git", "info")
	if err := os.RemoveAll(infoDir); err != nil {
		t.Fatal(err)
	}
	outsideDir := t.TempDir()
	if err := os.Symlink(outsideDir, infoDir); err != nil {
		t.Fatal(err)
	}
	if err := excludeIndexFromGit(context.Background(), root, db); err == nil {
		t.Fatal("expected error for symlinked .git/info")
	}
	if _, err := os.Stat(filepath.Join(outsideDir, "exclude")); !os.IsNotExist(err) {
		t.Fatalf("symlinked .git/info wrote outside .git")
	}

	// 4. Symlinked .git entry must be refused.
	realRepo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	compareTestGit(t, realRepo, "init", "-q")
	realExBefore, _ := os.ReadFile(filepath.Join(realRepo, ".git", "info", "exclude"))
	linkRepo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(realRepo, ".git"), filepath.Join(linkRepo, ".git")); err != nil {
		t.Fatal(err)
	}
	if err := excludeIndexFromGit(context.Background(), linkRepo, filepath.Join(linkRepo, ".trace-graph", "graph.db")); err == nil {
		t.Fatal("expected error for symlinked .git")
	}
	if realExAfter, _ := os.ReadFile(filepath.Join(realRepo, ".git", "info", "exclude")); !bytes.Equal(realExBefore, realExAfter) {
		t.Fatalf("symlinked .git modified target repo's exclude")
	}

	// 5. Untrusted .git file pointing gitdir at another unrelated repo must be refused.
	forgedRepo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(forgedRepo, ".git"), []byte("gitdir: "+filepath.Join(realRepo, ".git")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := excludeIndexFromGit(context.Background(), forgedRepo, filepath.Join(forgedRepo, ".trace-graph", "graph.db")); err == nil {
		t.Fatal("expected error for untrusted gitdir pointing to unrelated repo")
	}
	if realExAfter, _ := os.ReadFile(filepath.Join(realRepo, ".git", "info", "exclude")); !bytes.Equal(realExBefore, realExAfter) {
		t.Fatalf("untrusted gitdir modified unrelated repo's exclude")
	}

	// 6. Legitimate linked worktree must still succeed safely.
	if err := os.WriteFile(filepath.Join(realRepo, "main.go"), []byte("package p\nfunc A() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	compareTestGit(t, realRepo, "add", "main.go")
	compareTestGit(t, realRepo, "commit", "-qm", "init")
	wtDir := filepath.Join(t.TempDir(), "wt")
	compareTestGit(t, realRepo, "worktree", "add", "-q", "-b", "wt-branch", wtDir)
	wtDir, err = filepath.EvalSymlinks(wtDir)
	if err != nil {
		t.Fatal(err)
	}
	if err := excludeIndexFromGit(context.Background(), wtDir, filepath.Join(wtDir, ".trace-graph", "graph.db")); err != nil {
		t.Fatalf("legitimate linked worktree failed: %v", err)
	}
	exAfterWT, err := os.ReadFile(filepath.Join(realRepo, ".git", "info", "exclude"))
	if err != nil || strings.Count(string(exAfterWT), "/.trace-graph/\n") != 1 {
		t.Fatalf("worktree exclude entry missing: %q (err=%v)", exAfterWT, err)
	}

	// 7. Concurrent calls must not duplicate exclude lines.
	concRepo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	compareTestGit(t, concRepo, "init", "-q")
	concDB := filepath.Join(concRepo, ".trace-graph", "graph.db")
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = excludeIndexFromGit(context.Background(), concRepo, concDB)
		}()
	}
	wg.Wait()
	concEx, err := os.ReadFile(filepath.Join(concRepo, ".git", "info", "exclude"))
	if err != nil {
		t.Fatal(err)
	}
	if got := strings.Count(string(concEx), "/.trace-graph/\n"); got != 1 {
		t.Fatalf("concurrent excludeIndexFromGit wrote %d duplicate entries: %q", got, concEx)
	}

	// 8. Missing .git/info/exclude created atomically via O_CREAT|O_EXCL,
	// including under concurrent calls.
	missRepo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	compareTestGit(t, missRepo, "init", "-q")
	missExclude := filepath.Join(missRepo, ".git", "info", "exclude")
	if err := os.Remove(missExclude); err != nil && !os.IsNotExist(err) {
		t.Fatal(err)
	}
	missDB := filepath.Join(missRepo, ".trace-graph", "graph.db")
	var missWG sync.WaitGroup
	for i := 0; i < 8; i++ {
		missWG.Add(1)
		go func() {
			defer missWG.Done()
			if err := excludeIndexFromGit(context.Background(), missRepo, missDB); err != nil {
				t.Errorf("concurrent missing exclude failed: %v", err)
			}
		}()
	}
	missWG.Wait()
	missData, err := os.ReadFile(missExclude)
	if err != nil {
		t.Fatalf("missing exclude was not created: %v", err)
	}
	if got := strings.Count(string(missData), "/.trace-graph/\n"); got != 1 {
		t.Fatalf("missing exclude wrote %d entries, want 1: %q", got, missData)
	}

	// 9. Directory in place of .git/info/exclude must be refused.
	dirRepo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	compareTestGit(t, dirRepo, "init", "-q")
	dirExclude := filepath.Join(dirRepo, ".git", "info", "exclude")
	_ = os.Remove(dirExclude)
	if err := os.Mkdir(dirExclude, 0755); err != nil {
		t.Fatal(err)
	}
	if err := excludeIndexFromGit(context.Background(), dirRepo, filepath.Join(dirRepo, ".trace-graph", "graph.db")); err == nil {
		t.Fatal("expected error when .git/info/exclude is a directory")
	}
}

func TestDiscoverRepoRootValidatesGitMarkers(t *testing.T) {
	// 1. Empty .git directory (no HEAD) must NOT be treated as a repo root.
	emptyBase, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(emptyBase, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	emptySub := filepath.Join(emptyBase, "sub", "dir")
	if err := os.MkdirAll(emptySub, 0755); err != nil {
		t.Fatal(err)
	}
	if got := discoverRepoRoot(emptySub); got != emptySub {
		t.Fatalf("empty .git dir fooled discoverRepoRoot: got %q, want %q", got, emptySub)
	}

	// 2. .git directory with a symlinked HEAD must be refused.
	symHeadBase, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(symHeadBase, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	realHead := filepath.Join(t.TempDir(), "HEAD")
	if err := os.WriteFile(realHead, []byte("ref: refs/heads/main\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(realHead, filepath.Join(symHeadBase, ".git", "HEAD")); err == nil {
		symHeadSub := filepath.Join(symHeadBase, "nested")
		if err := os.MkdirAll(symHeadSub, 0755); err != nil {
			t.Fatal(err)
		}
		if got := discoverRepoRoot(symHeadSub); got != symHeadSub {
			t.Fatalf("symlinked .git/HEAD fooled discoverRepoRoot: got %q, want %q", got, symHeadSub)
		}
	}

	// 3. Regular .git file without valid "gitdir: <path>" prefix must be refused.
	for _, content := range []string{"", "not a gitdir\n", "gitdir:\n", "gitdir:   \n", "gitdir: /a\x00b\n"} {
		badFileBase, err := filepath.EvalSymlinks(t.TempDir())
		if err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(filepath.Join(badFileBase, ".git"), []byte(content), 0600); err != nil {
			t.Fatal(err)
		}
		badSub := filepath.Join(badFileBase, "sub")
		if err := os.MkdirAll(badSub, 0755); err != nil {
			t.Fatal(err)
		}
		if got := discoverRepoRoot(badSub); got != badSub {
			t.Fatalf("invalid .git file %q fooled discoverRepoRoot: got %q, want %q", content, got, badSub)
		}
	}

	// 4. Symlinked .git marker must be refused.
	realGitBase, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(realGitBase, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(realGitBase, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0600); err != nil {
		t.Fatal(err)
	}
	symGitBase, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.Symlink(filepath.Join(realGitBase, ".git"), filepath.Join(symGitBase, ".git")); err == nil {
		symGitSub := filepath.Join(symGitBase, "sub")
		if err := os.MkdirAll(symGitSub, 0755); err != nil {
			t.Fatal(err)
		}
		if got := discoverRepoRoot(symGitSub); got != symGitSub {
			t.Fatalf("symlinked .git fooled discoverRepoRoot: got %q, want %q", got, symGitSub)
		}
	}

	// 5. Valid .git directory with regular HEAD is discovered from subdirectories.
	validSub := filepath.Join(realGitBase, "a", "b")
	if err := os.MkdirAll(validSub, 0755); err != nil {
		t.Fatal(err)
	}
	if got := discoverRepoRoot(validSub); got != realGitBase {
		t.Fatalf("valid .git dir not discovered: got %q, want %q", got, realGitBase)
	}

	// 6. Valid linked worktree .git file starting with "gitdir: " is discovered.
	wtBase, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(wtBase, ".git"), []byte("gitdir: "+filepath.Join(realGitBase, ".git")+"\n"), 0600); err != nil {
		t.Fatal(err)
	}
	wtSub := filepath.Join(wtBase, "pkg", "sub")
	if err := os.MkdirAll(wtSub, 0755); err != nil {
		t.Fatal(err)
	}
	if got := discoverRepoRoot(wtSub); got != wtBase {
		t.Fatalf("valid linked worktree .git file not discovered: got %q, want %q", got, wtBase)
	}
}
