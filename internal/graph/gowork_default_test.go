//go:build !treesitter

package graph

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/UseTrace-SI/trace-graph/internal/store"
)

func workspaceFiles() map[string]string {
	return map[string]string{
		"go.work":               "go 1.24\nuse (\n ./app // caller\n \"./live library\"\n)\n",
		"app/go.mod":            "module example.test/app\n",
		"app/api/check_test.go": "package api\nimport \"testing\"\nimport lib \"example.test/lib\"\nfunc TestPrice(t *testing.T) { lib.Price() }\n",
		"live library/go.mod":   "module example.test/lib\n",
		"live library/lib.go":   "package lib\nfunc Price() int { return 1 }\n",
		"old/go.mod":            "module example.test/lib\n",
		"old/lib.go":            "package lib\nfunc Price() int { return 0 }\n",
	}
}

func TestGoWorkspaceSelectsOneCopyAndInvalidates(t *testing.T) {
	db, root := goTypeFixture(t, workspaceFiles())
	check := func(want goEdge) {
		t.Helper()
		expectEdges(t, goEdges(t, db, root, "call"), map[string]goEdge{"TestPrice->Price@4": want})
	}
	check(goEdge{"typed", "live library/lib.go:Price:2"})
	for _, tc := range []struct {
		work string
		want goEdge
	}{
		{"use ./app\nuse ./old\n", goEdge{"typed", "old/lib.go:Price:2"}},
		{"use ./app\nuse ./old\nuse \"./live library\"\n", goEdge{"unresolved", ""}},
		{"use ./old\n", goEdge{"unresolved", ""}}, // the caller is outside the workspace
	} {
		revisionTestWrite(t, root, "go.work", tc.work)
		report, err := AnalyzeRepoReport(context.Background(), root, db)
		if err != nil || report.Analyzed != 0 {
			t.Fatalf("workspace-only edit reparsed sources: %+v %v", report, err)
		}
		check(tc.want)
		if fresh, err := CheckFreshness(context.Background(), root, db); err != nil || fresh.State != FreshnessFresh {
			t.Fatalf("after refresh: %+v %v", fresh, err)
		}
	}
}

func TestGoWorkspaceCannotFallBackToRoot(t *testing.T) {
	db, root := goTypeFixture(t, map[string]string{
		"go.mod":      "module example.test/lib\n",
		"price/p.go":  "package price\nfunc Get(){}\n",
		"go.work":     "use ./app\n",
		"app/go.mod":  "module example.test/app\n",
		"app/main.go": "package main\nimport \"example.test/lib/price\"\nfunc main(){ price.Get() }\n",
	})
	want := map[string]goEdge{"main->Get@3": {"unresolved", ""}}
	expectEdges(t, goEdges(t, db, root, "call"), want)
	revisionTestWrite(t, root, "go.work", "use .\nuse ./app\n")
	if fresh, err := CheckFreshness(context.Background(), root, db); err != nil || fresh.State != FreshnessStale {
		t.Fatalf("after editing go.work: %+v %v", fresh, err)
	}
	if _, err := AnalyzeRepo(root, db); err != nil {
		t.Fatal(err)
	}
	expectEdges(t, goEdges(t, db, root, "call"), map[string]goEdge{"main->Get@3": {"typed", "price/p.go:Get:2"}})
	for _, invalid := range []string{"use (\n .\n ./app\n", strings.Repeat(" ", 1<<20) + "use .\nuse ./app\n"} {
		revisionTestWrite(t, root, "go.work", invalid)
		if _, err := AnalyzeRepo(root, db); err != nil {
			t.Fatal(err)
		}
		expectEdges(t, goEdges(t, db, root, "call"), want)
	}
	if err := os.Remove(filepath.Join(root, "go.work")); err != nil {
		t.Fatal(err)
	}
	if _, err := AnalyzeRepo(root, db); err != nil {
		t.Fatal(err)
	}
	expectEdges(t, goEdges(t, db, root, "call"), map[string]goEdge{"main->Get@3": {"typed", "price/p.go:Get:2"}})
}

func TestGoWorkspaceUsesEachCommit(t *testing.T) {
	ctx := context.Background()
	root := revisionTestRepo(t)
	for file, src := range workspaceFiles() {
		revisionTestWrite(t, root, file, src)
	}
	base := revisionTestCommit(t, root)
	revisionTestWrite(t, root, "go.work", "use ./app\nuse ./old\n")
	head := revisionTestCommit(t, root)
	revisionTestWrite(t, root, "go.work", "use ./app\n")
	revisionTestWrite(t, root, "old/go.mod", "module example.test/dirty\n")
	pair, err := PrepareRevisionPair(ctx, root, base, head)
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for side, target := range map[string]string{"base": "live library/lib.go:Price:2", "head": "old/lib.go:Price:2"} {
		if _, err := pair.AnalyzeForReview(ctx, side, db); err != nil {
			t.Fatal(err)
		}
		expectEdges(t, goEdges(t, db, root, "call"), map[string]goEdge{"TestPrice->Price@4": {"typed", target}})
	}
}

func TestGoWorkspaceRelevantTests(t *testing.T) {
	files := workspaceFiles()
	edit := map[string]string{"live library/lib.go": "package lib\nfunc Price() int { return 2 }\n"}
	out := testsFor(t, files, edit, 5)
	expectTests(t, out, "Price <- TestPrice typed 1")
	if len(out.Tests) != 1 || out.Tests[0].Package != "example.test/app/api" {
		t.Fatalf("tests: %+v", out.Tests)
	}
	delete(files, "go.work")
	delete(files, "old/go.mod")
	delete(files, "old/lib.go")
	expectTests(t, testsFor(t, files, edit, 5), "Price <- TestPrice typed 1")
}

func TestGoWorkspaceAmbiguousImportAndExclusions(t *testing.T) {
	files := map[string]string{
		"go.work":      "use .\nuse ./child\n",
		"go.mod":       "module example.com/a\n",
		"b/pkg.go":     "package b\nfunc Open(){}\n",
		"child/go.mod": "module example.com/a/b\n",
		"child/pkg.go": "package b\nfunc Open(){}\n",
		"main.go":      "package main\nimport \"example.com/a/b\"\nfunc main() { b.Open() }\n",
	}
	db, root := goTypeFixture(t, files)
	expectEdges(t, goEdges(t, db, root, "call"), map[string]goEdge{"main->Open@3": {"unresolved", ""}})
	for _, excluded := range []string{"go.work", "old/go.mod"} {
		files = workspaceFiles()
		files["go.work"] = "use ./app\nuse ./old\n"
		files[".traceignore"] = excluded + "\n"
		db, root = goTypeFixture(t, files)
		expectEdges(t, goEdges(t, db, root, "call"), map[string]goEdge{"TestPrice->Price@4": {"unresolved", ""}})
	}
}

func TestGoWorkspacePathsAndBudget(t *testing.T) {
	seen := map[string]bool{}
	p, err := readGoProject(func(name string) ([]byte, bool, error) {
		seen[name] = true
		if name == "go.work" {
			return []byte("use ../other\nuse /tmp/outside\nuse ./in\nreplace (\n example.com/dev => ../dev\n)\n"), true, nil
		}
		return []byte("module example.test/" + name), true, nil
	})
	if err != nil {
		t.Fatal(err)
	}
	modules, err := p.modules(map[string]bool{"in": true})
	if err != nil || len(seen) != 3 || modules["in"] != "example.test/in/go.mod" {
		t.Fatalf("modules %v, read %v, err %v", modules, seen, err)
	}
	if len(p.workspace) != 1 || !p.workspace["in"] {
		t.Fatalf("workspace %v", p.workspace)
	}
	large := []byte(strings.Repeat(" ", maxGoConfigBytes))
	p.read = func(string) ([]byte, bool, error) { return large, true, nil }
	if _, err := p.modules(map[string]bool{"a/b/c/d/e/f/g/h/i": true}); err == nil || !strings.Contains(err.Error(), "8 MiB") {
		t.Fatalf("aggregate limit: %v", err)
	}
}

// A report names Go tests by package and test name. A result from the active
// copy must not count for a test with the same name in the other one.
func TestGoWorkspaceInactiveTestHasNoReportPackage(t *testing.T) {
	files := workspaceFiles()
	const sameTest = "package lib\nimport \"testing\"\nfunc TestCopy(t *testing.T) { Price() }\n"
	files["live library/copy_test.go"] = sameTest
	files["old/copy_test.go"] = sameTest
	out := testsFor(t, files, map[string]string{"old/lib.go": "package lib\nfunc Price() int { return 3 }\n"}, 5)
	for _, test := range out.Tests {
		if test.File == "old/copy_test.go" {
			if test.Package != "" {
				t.Fatalf("inactive test can claim results from %q", test.Package)
			}
			return
		}
	}
	t.Fatal("the local syntax link to the inactive test disappeared")
}

func TestGoWorkspacePackageIdentityFromIndex(t *testing.T) {
	files := workspaceFiles()
	files["old/copy_test.go"] = "package lib\nimport \"testing\"\nfunc TestCopy(t *testing.T) { Price() }\n"
	db, root := goTypeFixture(t, files)
	revisionTestWrite(t, root, "go.work", "use ./old\n")
	read := func(file string) ([]byte, bool, error) {
		if strings.HasSuffix(file, "go.mod") {
			t.Fatalf("test plan re-read %q from the working tree", file)
		}
		source, ok := files[file]
		return []byte(source), ok, nil
	}
	lines := map[string][]LineRange{"old/lib.go": {{2, 2}}}
	ctx := context.Background()
	check := func(want string) {
		t.Helper()
		out, err := TestsForLines(ctx, db, root, read, lines, 5)
		if err != nil {
			t.Fatal(err)
		}
		for _, test := range out.Tests {
			if test.File == "old/copy_test.go" {
				if test.Package != want {
					t.Errorf("report package %q, want %q", test.Package, want)
				}
				return
			}
		}
		t.Fatal("missing copy test")
	}
	check("")
	if _, err := AnalyzeRepo(root, db); err != nil {
		t.Fatal(err)
	}
	check("example.test/lib")
}
