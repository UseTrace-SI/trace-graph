package cli

import (
	"bytes"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/UseTrace-SI/trace-graph/internal/graph"
)

func testsRepo(t *testing.T) (root string, write func(name, text string)) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	write = func(name, text string) {
		t.Helper()
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	compareTestGit(t, root, "init", "-q")
	write("go.mod", "module example.com/shop\n\ngo 1.24\n")
	write("pay/pay.go", "package pay\n\nfunc Retry(n int) int { return wait(n) }\n\nfunc wait(n int) int { return n * 2 }\n")
	write("pay/pay_test.go", "package pay\n\nimport \"testing\"\n\nfunc TestRetry(t *testing.T) { Retry(1) }\n")
	write("ship/ship.go", "package ship\n\nfunc Label() string { return \"x\" }\n")
	write("ship/ship_test.go", "package ship\n\nimport \"testing\"\n\nfunc TestLabel(t *testing.T) { Label() }\n")
	compareTestGit(t, root, "add", "-A")
	compareTestGit(t, root, "commit", "-qm", "base")
	return root, write
}

func runTests(t *testing.T, root string, args ...string) (string, error) {
	t.Helper()
	cmd := newRoot()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&bytes.Buffer{})
	cmd.SetArgs(append([]string{"--repo", root, "--db", filepath.Join(root, ".trace", "graph", "graph.db")}, args...))
	err := cmd.Execute()
	return out.String(), err
}

func TestTestsCommand(t *testing.T) {
	if !strings.HasPrefix(graph.Capabilities().Analyzer, "inventory") {
		t.Skip("the tree-sitter build resolves no calls")
	}
	root, write := testsRepo(t)
	write("pay/pay.go", "package pay\n\nfunc Retry(n int) int { return wait(n) }\n\nfunc wait(n int) int { return n * 3 }\n")
	compareTestGit(t, root, "commit", "-qam", "wait longer")

	out, err := runTests(t, root, "tests", "--base", "HEAD~1")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{"pay/pay.go:5  wait  (1 caller)", "typed    pay/pay_test.go:5  TestRetry", "reaches it through Retry"} {
		if !strings.Contains(out, want) {
			t.Errorf("output lacks %q:\n%s", want, out)
		}
	}
	if strings.Contains(out, "TestLabel") {
		t.Errorf("an unrelated test is listed:\n%s", out)
	}
	if _, err := os.Stat(filepath.Join(root, ".trace")); !os.IsNotExist(err) {
		t.Errorf("reading commits left something in the checkout: %v", err)
	}

	out, err = runTests(t, root, "tests", "--base", "HEAD~1", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var report testsReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatal(err)
	}
	if report.Protocol != 1 || len(report.HeadCommit) != 40 || len(report.BaseCommit) != 40 || report.Depth != 5 || len(report.Tests) != 1 || report.Tests[0].Package != "example.com/shop/pay" || report.Freshness != nil {
		t.Errorf("report: %s", out)
	}

	// Nothing to do is not an error.
	out, err = runTests(t, root, "tests", "--base", "HEAD")
	if err != nil || !strings.Contains(out, "No code changed.") {
		t.Errorf("no change: %v\n%s", err, out)
	}

	// Without a commit, the index and the checkout answer together.
	if _, err := runTests(t, root, "tests", "pay/pay.go:5"); err == nil || !strings.Contains(err.Error(), "refresh") {
		t.Errorf("without an index: %v", err)
	}
	if _, err := runTests(t, root, "refresh"); err != nil {
		t.Fatal(err)
	}
	out, err = runTests(t, root, "tests", "pay/pay.go:5")
	if err != nil || !strings.Contains(out, "from the index") || !strings.Contains(out, "TestRetry") {
		t.Errorf("from the index: %v\n%s", err, out)
	}
	write("ship/ship.go", "package ship\n\nfunc Label() string { return \"y\" }\n")
	out, err = runTests(t, root, "tests", "pay/pay.go:5")
	if err != nil || !strings.Contains(out, "Other files changed since the index was made") {
		t.Errorf("with another file changed: %v\n%s", err, out)
	}
	// Line numbers of a file that changed would point at other code.
	if _, err := runTests(t, root, "tests", "ship/ship.go:3"); err == nil || !strings.Contains(err.Error(), "ship/ship.go changed since it was indexed") {
		t.Errorf("a changed file: %v", err)
	}

	for want, args := range map[string][]string{
		"name the code":              {"tests"},
		"use either":                 {"tests", "pay/pay.go:5", "--base", "HEAD"},
		"names no line":              {"tests", "pay/pay.go"},
		"is not a line number":       {"tests", "pay/pay.go:x"},
		"relative to the repository": {"tests", "../pay.go:5"},
		"must be 1–10":               {"tests", "pay/pay.go:5", "--depth", "11"},
		"is not a readable file":     {"tests", "pay/none.go:5"},
		"has only":                   {"tests", "pay/pay.go:500"},
	} {
		if _, err := runTests(t, root, args...); err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: %v, want %q", args, err, want)
		}
	}
}

func TestMCPTests(t *testing.T) {
	if !strings.HasPrefix(graph.Capabilities().Analyzer, "inventory") {
		t.Skip("the tree-sitter build resolves no calls")
	}
	root, write := testsRepo(t)
	db := filepath.Join(t.TempDir(), "graph.db")
	client := connectMCP(t, root, db)
	var refreshed mcpRefreshOutput
	if msg := callMCP(t, client, "graph_refresh", nil, &refreshed); msg != "" {
		t.Fatal(msg)
	}
	var report testsReport
	if msg := callMCP(t, client, "graph_tests", map[string]any{"file": "pay/pay.go", "lines": "5, 1-3"}, &report); msg != "" {
		t.Fatal(msg)
	}
	if len(report.Changed) != 3 || len(report.Tests) != 2 || report.Freshness == nil || report.Freshness.State != graph.FreshnessFresh || report.Truncated {
		t.Errorf("report: %+v", report)
	}
	// Many tests fit the size of one answer, best first.
	var many strings.Builder
	many.WriteString("package pay\n\nimport \"testing\"\n\n")
	for range 60 {
		many.WriteString("func Test" + strings.Repeat("X", 1+strings.Count(many.String(), "\nfunc")) + "(t *testing.T) { Retry(1) }\n")
	}
	write("pay/many_test.go", many.String())
	if msg := callMCP(t, client, "graph_refresh", nil, &refreshed); msg != "" {
		t.Fatal(msg)
	}
	report = testsReport{}
	if msg := callMCP(t, client, "graph_tests", map[string]any{"file": "pay/pay.go", "lines": "3", "limit": 50}, &report); msg != "" {
		t.Fatal(msg)
	}
	if code := report.Changed[0]; !report.Truncated || len(code.Tests) != 50 || len(report.Tests) != 50 || code.TestCount != 61 || code.Tests[0].Test != "pay/pay_test.go:TestRetry:5" {
		t.Errorf("cut to %d links and %d tests of %d, first %s", len(code.Tests), len(report.Tests), code.TestCount, code.Tests[0].Test)
	}
	for want, args := range map[string]map[string]any{
		"is not a line number": {"file": "pay/pay.go", "lines": ""},
		"depth must be 1-10":   {"file": "pay/pay.go", "lines": "3", "depth": 11},
		"limit must be 1-50":   {"file": "pay/pay.go", "lines": "3", "limit": 51},
		"file is required":     {"file": "", "lines": "3"},
		"must be relative":     {"file": "/etc/passwd", "lines": "3"},
	} {
		if msg := callMCP(t, client, "graph_tests", args, &report); !strings.Contains(msg, want) {
			t.Errorf("%v: %q, want %q", args, msg, want)
		}
	}
}

// An answer about many declarations keeps the size limit and names what it
// leaves out.
func TestMCPTestsStayWithinTheSizeLimit(t *testing.T) {
	if !strings.HasPrefix(graph.Capabilities().Analyzer, "inventory") {
		t.Skip("the tree-sitter build resolves no calls")
	}
	root, write := testsRepo(t)
	var code, tests strings.Builder
	code.WriteString("package pay\n")
	tests.WriteString("package pay\n\nimport \"testing\"\n")
	const declarations = 390
	for i := range declarations {
		fmt.Fprintf(&code, "func HandleTheRequestNumber%04dWithALongName() int { return 1 }\n", i)
		fmt.Fprintf(&tests, "func TestTheRequestNumber%04dWithALongName(t *testing.T) { HandleTheRequestNumber%04dWithALongName() }\n", i, i)
	}
	write("pay/many.go", code.String())
	write("pay/many_test.go", tests.String())
	client := connectMCP(t, root, filepath.Join(t.TempDir(), "graph.db"))
	var refreshed mcpRefreshOutput
	if msg := callMCP(t, client, "graph_refresh", nil, &refreshed); msg != "" {
		t.Fatal(msg)
	}
	ask := func(file, lines string) testsReport {
		t.Helper()
		var report testsReport
		if msg := callMCP(t, client, "graph_tests", map[string]any{"file": file, "lines": lines}, &report); msg != "" {
			t.Fatal(msg)
		}
		encoded, err := json.Marshal(report)
		if err != nil {
			t.Fatal(err)
		}
		if len(encoded) > maxMCPBytes {
			t.Errorf("%s:%s: %d bytes", file, lines, len(encoded))
		}
		return report
	}
	report := ask("pay/many.go", fmt.Sprintf("2-%d", declarations+1))
	kept := len(report.Changed)
	if !report.Truncated || kept == 0 || kept == declarations || len(report.Skipped) != 1 {
		t.Fatalf("truncated %v with %d declarations, skipped %+v", report.Truncated, kept, report.Skipped)
	}
	if left := report.Skipped[0]; left.Reason != graph.SkippedLimit || len(left.Lines) != 1 || left.Lines[0] != (graph.LineRange{Start: kept + 2, End: declarations + 1}) {
		t.Errorf("after %d declarations, skipped %+v", kept, left)
	}
	if report := ask("pay/many_test.go", fmt.Sprintf("4-%d", declarations+3)); !report.Truncated || len(report.ChangedTests) == 0 {
		t.Errorf("truncated %v with %d changed tests", report.Truncated, len(report.ChangedTests))
	}
	if report := ask("pay/many.go", "2-4"); report.Truncated || len(report.Changed) != 3 || len(report.Tests) != 3 || len(report.Skipped) != 0 {
		t.Errorf("a small answer was cut: %+v", report)
	}
}
