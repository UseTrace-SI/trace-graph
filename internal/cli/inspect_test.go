package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/UseTrace-SI/trace-graph/internal/graph"
)

func TestInspectTracePathIsDirectedAndChangesUsesZeroContext(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", root}, args...)...)
		c.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.invalid",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.invalid",
		)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	src := "package p\n\nfunc Shared() {}\n\nfunc CallerA() { Shared() }\n\nfunc CallerB() { Shared() }\n"
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte(src), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "main.go")
	git("commit", "-q", "-m", "init")

	dbFile := filepath.Join(t.TempDir(), "graph.db")
	run := func(args ...string) (string, error) {
		var out bytes.Buffer
		cmd := newRoot()
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(append([]string{"--repo", root, "--db", dbFile}, args...))
		err := cmd.Execute()
		return out.String(), err
	}

	// Unindexed DB must fail inspect dead-code instead of printing "no dead code".
	if _, err := run("inspect", "dead-code"); err == nil {
		t.Fatal("expected inspect dead-code to fail before analyze")
	}

	if out, err := run("analyze"); err != nil {
		t.Fatalf("analyze: %v\n%s", err, out)
	}

	// Directed trace-path: CallerA -> Shared -> CallerB must NOT exist.
	if _, err := run("inspect", "trace-path", "CallerA", "CallerB"); err == nil {
		t.Fatal("expected no directed path from CallerA to CallerB")
	}
	if !strings.HasPrefix(graph.Capabilities().Analyzer, "treesitter") {
		if out, err := run("inspect", "trace-path", "CallerA", "Shared", "--json"); err != nil {
			t.Fatalf("trace-path CallerA->Shared: %v\n%s", err, out)
		}
	}

	// Modify only CallerB; with -U0 CallerA (2 lines above) must NOT be tagged.
	updated := "package p\n\nfunc Shared() {}\n\nfunc CallerA() { Shared() }\n\nfunc CallerB() { Shared(); _ = 1 }\n"
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte(updated), 0600); err != nil {
		t.Fatal(err)
	}
	out, err := run("inspect", "changes", "--json")
	if err != nil {
		t.Fatalf("inspect changes: %v\n%s", err, out)
	}
	var report inspectChangesReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatal(err)
	}
	for _, h := range report.Hunks {
		for _, s := range h.Symbols {
			if s.Name == "CallerA" {
				t.Fatalf("context bleed tagged untouched CallerA: %+v", report)
			}
		}
	}

	// inspect complexity must emit unscoped symbol IDs matching other inspect commands.
	cplxOut, err := run("inspect", "complexity", "--json")
	if err != nil {
		t.Fatalf("inspect complexity: %v\n%s", err, cplxOut)
	}
	var cplx complexityReport
	if err := json.Unmarshal([]byte(cplxOut), &cplx); err != nil {
		t.Fatal(err)
	}
	if len(cplx.Symbols) == 0 {
		t.Fatal("expected complexity symbols")
	}
	for _, s := range cplx.Symbols {
		if s.ID != graph.UnscopedID(s.ID) {
			t.Fatalf("complexity returned scoped ID %q", s.ID)
		}
	}
}

func TestRunGitDiffUnbornHEADWithUnstagedChanges(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	git := func(args ...string) {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", root}, args...)...)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	// Stage a.go, then add an unstaged function to a.go; also intent-to-add b.go.
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package p\nfunc Staged() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "a.go")
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package p\nfunc Staged() {}\nfunc Unstaged() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "b.go"), []byte("package p\nfunc IntentOnly() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "-N", "b.go")

	diff, err := runGitDiff(context.Background(), root)
	if err != nil {
		t.Fatalf("runGitDiff on unborn HEAD: %v", err)
	}
	for _, want := range []string{"func Staged()", "func Unstaged()", "func IntentOnly()"} {
		if !strings.Contains(diff, want) {
			t.Fatalf("unborn HEAD diff missing %q:\n%s", want, diff)
		}
	}
}

func TestRunGitDiffDisablesTextconv(t *testing.T) {
	if _, err := exec.LookPath("git"); err != nil {
		t.Skip("git not installed")
	}
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	marker := filepath.Join(t.TempDir(), "textconv-executed")
	git := func(args ...string) {
		t.Helper()
		c := exec.Command("git", append([]string{"-C", root}, args...)...)
		c.Env = append(os.Environ(),
			"GIT_AUTHOR_NAME=Test", "GIT_AUTHOR_EMAIL=test@example.invalid",
			"GIT_COMMITTER_NAME=Test", "GIT_COMMITTER_EMAIL=test@example.invalid",
		)
		if out, err := c.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	git("init", "-q")
	if err := os.WriteFile(filepath.Join(root, ".gitattributes"), []byte("*.go diff=evil\n"), 0600); err != nil {
		t.Fatal(err)
	}
	// If textconv runs, it creates marker and fails the diff.
	git("config", "diff.evil.textconv", "sh -c 'echo ran > \"$1\"; exit 1' _ "+filepath.ToSlash(marker))

	// Case 1: unborn HEAD
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package p\nfunc Unborn() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	git("add", "a.go")
	diff, err := runGitDiff(context.Background(), root)
	if err != nil {
		t.Fatalf("runGitDiff unborn HEAD failed (textconv may have run): %v", err)
	}
	if !strings.Contains(diff, "func Unborn()") {
		t.Fatalf("unexpected unborn diff: %s", diff)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("textconv executed on unborn HEAD")
	}

	// Case 2: committed HEAD with working-tree edit
	git("add", ".gitattributes", "a.go")
	git("commit", "-qm", "init")
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package p\nfunc Unborn() {}\nfunc Edited() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	diff, err = runGitDiff(context.Background(), root)
	if err != nil {
		t.Fatalf("runGitDiff HEAD failed (textconv may have run): %v", err)
	}
	if !strings.Contains(diff, "func Edited()") {
		t.Fatalf("unexpected HEAD diff: %s", diff)
	}
	if _, err := os.Stat(marker); !os.IsNotExist(err) {
		t.Fatalf("textconv executed on HEAD diff")
	}
}

func TestParseGitDiffIgnoresHunkBodyMarkerLines(t *testing.T) {
	diff := strings.Join([]string{
		"diff --git a/schema.sql b/schema.sql",
		"index 1111111..2222222 100644",
		"--- a/schema.sql",
		"+++ b/schema.sql",
		"@@ -2,2 +2,1 @@",
		"--- deleted SQL comment",
		"-SELECT 1;",
		"+SELECT 2;",
		"@@ -10,0 +9,2 @@",
		"+++ added plus-plus line",
		"+SELECT 3;",
		"@@ -20 +21 @@",
		"-OLD",
		"+NEW",
		"diff --git a/counter.lua b/counter.lua",
		"index 3333333..4444444 100644",
		"--- a/counter.lua",
		"+++ b/counter.lua",
		"@@ -1 +1 @@",
		"--- lua comment",
		"+++ counter",
		"@@ -5 +5 @@",
		"-a",
		"+b",
	}, "\n") + "\n"

	hunks := parseGitDiff(diff)
	if len(hunks) != 5 {
		t.Fatalf("got %d hunks, want 5: %+v", len(hunks), hunks)
	}
	for i := 0; i < 3; i++ {
		if hunks[i].OldFile != "schema.sql" || hunks[i].NewFile != "schema.sql" {
			t.Fatalf("hunk %d corrupted file attribution: %+v", i, hunks[i])
		}
	}
	for i := 3; i < 5; i++ {
		if hunks[i].OldFile != "counter.lua" || hunks[i].NewFile != "counter.lua" {
			t.Fatalf("hunk %d corrupted file attribution: %+v", i, hunks[i])
		}
	}
}

func TestInspectDeadCodeRejectsInvalidExcludeGlobAndBoundariesDeterministic(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dbFile := filepath.Join(t.TempDir(), "graph.db")
	if err := os.MkdirAll(filepath.Join(root, "a"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(root, "b"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "go.mod"), []byte("module example.com/btest\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "b", "b.go"), []byte("package b\nfunc Zeta() {}\nfunc Alpha() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(root, "a", "a.go"), []byte("package a\nimport \"example.com/btest/b\"\nfunc Caller() {\n\tb.Zeta()\n\tb.Alpha()\n\tb.Alpha()\n}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runContextCLI(t, root, dbFile, "refresh")

	// Invalid glob pattern in dead-code --exclude must return an error.
	var out bytes.Buffer
	cmd := newRoot()
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs([]string{"--repo", root, "--db", dbFile, "inspect", "dead-code", "--exclude", "["})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "invalid exclude pattern") {
		t.Fatalf("expected invalid exclude pattern error, got err=%v out=%s", err, out.String())
	}

	// Deterministic ordering of cross-boundary calls with same FromBoundary/ToBoundary/From.
	if !strings.HasPrefix(graph.Capabilities().Analyzer, "treesitter") {
		var rep boundariesReport
		raw := runContextCLI(t, root, dbFile, "inspect", "boundaries", "--json")
		if err := json.Unmarshal(raw, &rep); err != nil {
			t.Fatal(err)
		}
		if len(rep.CrossBoundaryCalls) != 3 {
			t.Fatalf("expected 3 cross-boundary calls, got %+v", rep.CrossBoundaryCalls)
		}
		c := rep.CrossBoundaryCalls
		if c[0].To != "Alpha" || c[0].Line != 5 || c[1].To != "Alpha" || c[1].Line != 6 || c[2].To != "Zeta" || c[2].Line != 4 {
			t.Fatalf("cross-boundary calls not deterministically sorted by To/File/Line: %+v", c)
		}
	}
}
