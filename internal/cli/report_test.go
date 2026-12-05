package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestReportCommandMarkdownAndHTML(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	path := filepath.Join(t.TempDir(), "graph.db")
	src := "package p\nfunc Alpha(){}\nfunc Beta(){Alpha()}\nfunc Gamma(){Beta(); Alpha()}\n"
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte(src), 0600); err != nil {
		t.Fatal(err)
	}
	run := func(args ...string) string {
		t.Helper()
		var out bytes.Buffer
		cmd := newRoot()
		cmd.SetOut(&out)
		cmd.SetErr(&out)
		cmd.SetArgs(append([]string{"--repo", root, "--db", path}, args...))
		if err := cmd.Execute(); err != nil {
			t.Fatalf("%v: %v (%s)", args, err, &out)
		}
		return out.String()
	}
	run("analyze")

	// 1. Markdown to stdout (default)
	md := run("report", "--format", "md")
	for _, want := range []string{
		"# Trace Graph Architecture Report",
		"## Symbol Breakdown",
		"## Hotspot Files",
		"`main.go`",
		"**Unresolved calls:**",
	} {
		if !strings.Contains(md, want) {
			t.Fatalf("markdown report missing %q:\n%s", want, md)
		}
	}

	// 2. Self-contained HTML (zero external CDNs, strict CSP)
	htmlOut := filepath.Join(t.TempDir(), "report.html")
	msg := run("report", "--format", "html", "--out", htmlOut)
	if !strings.Contains(msg, htmlOut) {
		t.Fatalf("expected output path in message: %q", msg)
	}
	raw, err := os.ReadFile(htmlOut)
	if err != nil {
		t.Fatal(err)
	}
	doc := string(raw)
	for _, want := range []string{
		"<!DOCTYPE html>",
		"Content-Security-Policy",
		"Trace Graph Architecture Report",
		"main.go",
		`id="filter"`,
	} {
		if !strings.Contains(doc, want) {
			t.Fatalf("html report missing %q", want)
		}
	}
	for _, forbidden := range []string{"http://", "https://", "cdn.jsdelivr.net"} {
		if strings.Contains(doc, forbidden) {
			t.Fatalf("html report must be zero-CDN/self-contained, found %q", forbidden)
		}
	}

	// 3. JSON output mode
	jsonStr := run("report", "--format", "md", "--json")
	var rep graphReport
	if err := json.Unmarshal([]byte(jsonStr), &rep); err != nil {
		t.Fatalf("invalid json report: %v\n%s", err, jsonStr)
	}
	if rep.Files != 1 || rep.Symbols < 3 {
		t.Fatalf("unexpected report counts: %+v", rep)
	}
	if rep.CallEdges+rep.UnresolvedCalls != 3 {
		t.Fatalf("expected all three call observations to be counted: %+v", rep)
	}
	if rep.CallEdges > 0 && (!strings.Contains(md, "`Alpha`") || !strings.Contains(doc, "Alpha")) {
		t.Fatal("the resolved call is missing from a report")
	}
	if rep.CallEdges == 0 && (!strings.Contains(md, "no resolved call relationships") || !strings.Contains(doc, "Unresolved calls: 3")) {
		t.Fatal("the report does not explain missing call targets")
	}
}
