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

func TestRepoMapFitsEveryBudget(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dbFile := filepath.Join(t.TempDir(), "graph.db")
	src := "package p\n\nfunc Alpha() { Beta() }\nfunc Beta() { Gamma() }\nfunc Gamma() {}\nfunc Unused() {}\n"
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte(src), 0600); err != nil {
		t.Fatal(err)
	}
	runContextCLI(t, root, dbFile, "refresh")

	db, err := openReadIndex(t.Context(), dbFile)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	for _, tokens := range []int{1, 2, 4, 8, 16, 64, 1024} {
		out, err := repoMapFor(t.Context(), db, root, tokens)
		if err != nil {
			t.Fatalf("tokens %d: %v", tokens, err)
		}
		if estimateTokens(out.Text) > tokens {
			t.Fatalf("tokens %d: text uses %d estimated tokens", tokens, estimateTokens(out.Text))
		}
		if out.UsedTokens != estimateTokens(out.Text) {
			t.Fatalf("tokens %d: used %d, estimate %d", tokens, out.UsedTokens, estimateTokens(out.Text))
		}
		if out.Tokens != tokens || out.Protocol != 1 || out.Repo != root {
			t.Fatalf("tokens %d: %+v", tokens, out)
		}
	}
	// A generous budget includes every symbol.
	out, err := repoMapFor(t.Context(), db, root, 1024)
	if err != nil {
		t.Fatal(err)
	}
	if out.Symbols != 4 || out.Truncated || out.OmittedSymbols != 0 {
		t.Fatalf("generous budget: %+v", out)
	}
	if !strings.Contains(out.Text, "main.go:") || !strings.Contains(out.Text, "func Alpha") {
		t.Fatalf("map text: %q", out.Text)
	}
	// The smallest budget cannot fit even the file header.
	tiny, err := repoMapFor(t.Context(), db, root, 1)
	if err != nil {
		t.Fatal(err)
	}
	if tiny.Text != "" || !tiny.Truncated || tiny.OmittedSymbols != 4 {
		t.Fatalf("tiny budget: %+v", tiny)
	}
}

func TestRepoMapOmitsOrphanEmptyFileHeaders(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dbFile := filepath.Join(t.TempDir(), "graph.db")
	files := map[string]string{
		"a.go": "package p\nfunc Short() { VeryLongSymbolNameThatWillNotFitInTightBudget() }\n",
		"b.go": "package p\nfunc VeryLongSymbolNameThatWillNotFitInTightBudget() {}\n",
	}
	for name, src := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(src), 0600); err != nil {
			t.Fatal(err)
		}
	}
	runContextCLI(t, root, dbFile, "refresh")
	db, err := openReadIndex(t.Context(), dbFile)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Sweep every small token budget including exact boundaries where a file
	// header fits on its own but none of its symbols fit beneath it.
	for tokens := 1; tokens <= 60; tokens++ {
		out, err := repoMapFor(t.Context(), db, root, tokens)
		if err != nil {
			t.Fatalf("tokens=%d: %v", tokens, err)
		}
		if estimateTokens(out.Text) > tokens {
			t.Fatalf("tokens=%d: exceeded budget (%d)", tokens, estimateTokens(out.Text))
		}
		if out.Symbols+out.OmittedSymbols != 2 {
			t.Fatalf("tokens=%d: symbol accounting mismatch %+v", tokens, out)
		}
		lines := strings.Split(strings.TrimSuffix(out.Text, "\n"), "\n")
		if out.Text == "" {
			lines = nil
		}
		headers := 0
		for i, line := range lines {
			if !strings.HasPrefix(line, "  ") {
				headers++
				if i+1 >= len(lines) || !strings.HasPrefix(lines[i+1], "  ") {
					t.Fatalf("tokens=%d: orphan empty header %q in map:\n%s", tokens, line, out.Text)
				}
			}
		}
		if headers != len(out.Files) {
			t.Fatalf("tokens=%d: %d headers in text != %d files in report:\n%s", tokens, headers, len(out.Files), out.Text)
		}
	}
}

func TestRepoMapEmptyIndex(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dbFile := filepath.Join(t.TempDir(), "graph.db")
	runContextCLI(t, root, dbFile, "refresh")
	db, err := openReadIndex(t.Context(), dbFile)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	out, err := repoMapFor(t.Context(), db, root, 100)
	if err != nil {
		t.Fatal(err)
	}
	if out.Text != "" || out.UsedTokens != 0 || out.Symbols != 0 || out.Truncated || len(out.Files) != 0 {
		t.Fatalf("empty index: %+v", out)
	}
}

func TestRepoMapLargeRepositoryOmitsAndReports(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dbFile := filepath.Join(t.TempDir(), "graph.db")
	for f := 0; f < 20; f++ {
		var src strings.Builder
		src.WriteString("package p\n")
		for i := 0; i < 10; i++ {
			fmt.Fprintf(&src, "func F%02d_%02d() { F%02d_%02d() }\n", f, i, f, (i+1)%10)
		}
		if err := os.WriteFile(filepath.Join(root, fmt.Sprintf("f%02d.go", f)), []byte(src.String()), 0600); err != nil {
			t.Fatal(err)
		}
	}
	runContextCLI(t, root, dbFile, "refresh")
	db, err := openReadIndex(t.Context(), dbFile)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	out, err := repoMapFor(t.Context(), db, root, 120)
	if err != nil {
		t.Fatal(err)
	}
	if out.Text == "" || estimateTokens(out.Text) > 120 || !out.Truncated || out.OmittedSymbols == 0 {
		t.Fatalf("bounded map: used %d, omitted %d, truncated %v", out.UsedTokens, out.OmittedSymbols, out.Truncated)
	}
	if out.Symbols+out.OmittedSymbols != 200 {
		t.Fatalf("symbol accounting: included %d omitted %d", out.Symbols, out.OmittedSymbols)
	}
	full, err := repoMapFor(t.Context(), db, root, 100000)
	if err != nil {
		t.Fatal(err)
	}
	if full.Symbols != 200 || full.Truncated {
		t.Fatalf("full map: %d symbols, truncated %v", full.Symbols, full.Truncated)
	}
}

func TestMapCommandValidationAndJSON(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dbFile := filepath.Join(t.TempDir(), "graph.db")
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package p\nfunc A() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runContextCLI(t, root, dbFile, "refresh")
	out := runContextCLI(t, root, dbFile, "map", "--tokens", "64", "--json")
	var got repoMap
	if err := json.Unmarshal(out, &got); err != nil {
		t.Fatal(err)
	}
	if got.Tokens != 64 || !strings.Contains(got.Text, "func A") {
		t.Fatalf("map json: %+v", got)
	}
	var stderr bytes.Buffer
	cmd := newRoot()
	cmd.SetOut(&stderr)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"--repo", root, "--db", dbFile, "map", "--tokens", "0"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "tokens must be 1-100000") {
		t.Fatalf("bad tokens: %v", err)
	}
}

func TestVizTextDiagramFormats(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dbFile := filepath.Join(t.TempDir(), "graph.db")
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package p\nfunc A() { B() }\nfunc B() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runContextCLI(t, root, dbFile, "refresh")
	mermaid := string(runContextCLI(t, root, dbFile, "viz", "--format", "mermaid", "--limit", "10"))
	if !strings.HasPrefix(mermaid, "graph LR") || !strings.Contains(mermaid, "n0 --> n1") {
		t.Fatalf("mermaid: %q", mermaid)
	}
	if !strings.HasPrefix(graph.Capabilities().Analyzer, "treesitter") && !strings.Contains(mermaid, "-->|call|") {
		t.Fatalf("mermaid call edge: %q", mermaid)
	}
	dot := string(runContextCLI(t, root, dbFile, "viz", "--format", "dot", "--limit", "10"))
	if !strings.HasPrefix(dot, "digraph trace_graph {") || !strings.HasSuffix(strings.TrimSpace(dot), "}") {
		t.Fatalf("dot: %q", dot)
	}
	if !strings.HasPrefix(graph.Capabilities().Analyzer, "treesitter") && !strings.Contains(dot, "label=\"call\"") {
		t.Fatalf("dot call edge: %q", dot)
	}
	var stderr bytes.Buffer
	cmd := newRoot()
	cmd.SetOut(&stderr)
	cmd.SetErr(&stderr)
	cmd.SetArgs([]string{"--repo", root, "--db", dbFile, "viz", "--format", "svg"})
	if err := cmd.Execute(); err == nil || !strings.Contains(err.Error(), "unsupported format") {
		t.Fatalf("bad format: %v", err)
	}
}
