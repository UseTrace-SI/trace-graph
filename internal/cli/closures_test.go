//go:build !treesitter

package cli

import (
	"encoding/json"
	"io/fs"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"testing"
)

// copyFixture copies testdata/<name> into a fresh directory, so indexing
// never writes into the source tree.
func copyFixture(t *testing.T, name string) string {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	source := filepath.Join("testdata", name)
	err = filepath.WalkDir(source, func(path string, entry fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(source, path)
		if err != nil {
			return err
		}
		if entry.IsDir() {
			return os.MkdirAll(filepath.Join(root, rel), 0755)
		}
		data, err := os.ReadFile(path)
		if err != nil {
			return err
		}
		return os.WriteFile(filepath.Join(root, rel), data, 0644)
	})
	if err != nil {
		t.Fatal(err)
	}
	return root
}

// Calls inside closures and package-level initializers used to be dropped,
// so a function called only from command callbacks (trace-cli's
// companions.Refresh) had no callers and dead-code listed most live
// functions. The fixture in testdata/closures mirrors those shapes.
func TestRegressionClosureAndInitializerCallsHaveCallers(t *testing.T) {
	root := copyFixture(t, "closures")
	db := filepath.Join(t.TempDir(), "graph.db")
	run := func(args ...string) string {
		t.Helper()
		return runRoot(t, append([]string{"--repo", root, "--db", db}, args...)...)
	}
	run("refresh")

	callers := func(symbol string) string {
		t.Helper()
		var names []string
		for _, line := range strings.Split(run("neighbors", symbol), "\n") {
			if strings.HasPrefix(line, "  ") && !strings.Contains(line, "  func") && !strings.Contains(line, "  method") {
				fields := strings.Fields(line)
				names = append(names, fields[0]+"@"+fields[1])
			}
		}
		sort.Strings(names)
		return strings.Join(names, " ")
	}
	want := "companionsCommand@cli/cli.go:16 connectCommand@cli/cli.go:24 daemonCommand@cli/cli.go:33 importCommand@cli/cli.go:38 importCommand@cli/cli.go:39 pullCommand@cli/cli.go:45 root@cli/cli.go:51"
	if got := callers("companions/companions.go:Refresh:13"); got != want {
		t.Fatalf("Refresh callers:\n got %s\nwant %s", got, want)
	}
	var impact impactReport
	if err := json.Unmarshal([]byte(run("impact", "companions/companions.go:Refresh:13", "--depth", "1", "--json")), &impact); err != nil {
		t.Fatal(err)
	}
	if len(impact.Nodes) != 6 {
		t.Fatalf("impact found %d callers, want 6: %+v", len(impact.Nodes), impact.Nodes)
	}
	if got := callers("newWorker"); got != "defaultWorker@companions/companions.go:21" {
		t.Fatalf("initializer caller: %q", got)
	}
	if got := callers("register"); got != "(init)@companions/companions.go:25" {
		t.Fatalf("blank initializer caller: %q", got)
	}

	var report deadCodeReport
	if err := json.Unmarshal([]byte(run("inspect", "dead-code", "--all", "--json")), &report); err != nil {
		t.Fatal(err)
	}
	var dead []string
	for _, s := range report.Symbols {
		name := s.Name
		if s.Name == "platformName" {
			name += "(either variant)"
		}
		dead = append(dead, name+":"+s.Confidence)
	}
	sort.Strings(dead)
	if got := strings.Join(dead, " "); got != "ServeThing:low neverCalled:high platformName(either variant):low unusedHelper:high" {
		t.Fatalf("dead code: %s\n%+v", got, report.Symbols)
	}
	if err := json.Unmarshal([]byte(run("inspect", "dead-code", "--json")), &report); err != nil {
		t.Fatal(err)
	}
	if len(report.Symbols) != 2 || report.LowConfidenceOmitted != 2 {
		t.Fatalf("default dead-code lists high confidence only: %+v", report)
	}
	if text := run("inspect", "dead-code"); !strings.Contains(text, "2 low-confidence result(s) omitted; use --all") {
		t.Fatalf("text dead-code: %s", text)
	}
}
