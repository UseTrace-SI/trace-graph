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
