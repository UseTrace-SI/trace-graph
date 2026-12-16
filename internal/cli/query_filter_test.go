package cli

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestParseWhere(t *testing.T) {
	valid := []struct {
		text  string
		field string
		op    string
	}{
		{"kind=func", "kind", "="},
		{"file != a.go", "file", "!="},
		{"line>=100", "line", ">="},
		{"line < 3", "line", "<"},
		{"name='two words'", "name", "="},
		{"KIND=method", "kind", "="},
	}
	for _, tc := range valid {
		clause, err := parseWhere(tc.text)
		if err != nil {
			t.Fatalf("%q: %v", tc.text, err)
		}
		if clause.Field != tc.field || clause.Op != tc.op {
			t.Fatalf("%q parsed as %+v", tc.text, clause)
		}
	}
	invalid := map[string]string{
		"":                                  "empty",
		"kind":                              "no operator",
		"table=secrets":                     "unknown where field",
		"kind~func":                         "no operator",
		"line=abc":                          "non-negative integer",
		"line=-1":                           "non-negative integer",
		"kind>func":                         "supports only = and !=",
		"kind=":                             "empty value",
		"kind=" + strings.Repeat("x", 1100): "exceeds",
	}
	for text, want := range invalid {
		_, err := parseWhere(text)
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Fatalf("%q: got %v, want %q", text, err, want)
		}
	}
}

func TestQueryWhereIsReadOnlyLimitedAndParameterized(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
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
	src := "package p\n\nfunc Alpha() {}\nfunc Beta() { Alpha() }\nvar Value = 1\n"
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte(src), 0600); err != nil {
		t.Fatal(err)
	}

	// A lookup never creates the index.
	if _, err := run("query", "--where", "kind=func"); err == nil {
		t.Fatal("query without an index succeeded")
	}
	if _, err := os.Stat(dbFile); !os.IsNotExist(err) {
		t.Fatalf("query created the index: %v", err)
	}
	if _, err := run("refresh"); err != nil {
		t.Fatal(err)
	}

	out, err := run("query", "--where", "kind=func", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var list symbolList
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Symbols) != 2 {
		t.Fatalf("kind=func: %+v", list)
	}

	out, err = run("query", "--where", "kind=func", "--where", "line>=4", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Symbols) != 1 || list.Symbols[0].Name != "Beta" {
		t.Fatalf("line filter: %+v", list)
	}

	// The default --limit with --where is 100 and 1000 is the maximum.
	out, err = run("query", "--where", "kind=func", "--limit", "1", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Symbols) != 1 || !list.Truncated {
		t.Fatalf("limit: %+v", list)
	}
	if _, err := run("query", "--where", "kind=func", "--limit", "1001"); err == nil || !strings.Contains(err.Error(), "1-1000") {
		t.Fatalf("oversized limit: %v", err)
	}

	// A value that looks like SQL is a bound string, never SQL.
	out, err = run("query", "--where", "kind=func OR 1=1", "--json")
	if err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		t.Fatal(err)
	}
	if len(list.Symbols) != 0 {
		t.Fatalf("injection returned rows: %+v", list)
	}

	if _, err := run("query", "--where", "repo=other"); err == nil || !strings.Contains(err.Error(), "unknown where field") {
		t.Fatalf("unknown field: %v", err)
	}
	if _, err := run("query"); err == nil || !strings.Contains(err.Error(), "needs words or --where") {
		t.Fatalf("empty query: %v", err)
	}
}

func TestQueryAndSymbolsExposeEndLineJSON(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dbFile := filepath.Join(t.TempDir(), "graph.db")
	src := "package p\n\nfunc MultiLine() {\n\t_ = 1\n\t_ = 2\n}\n"
	if err := os.WriteFile(filepath.Join(root, "multi.go"), []byte(src), 0600); err != nil {
		t.Fatal(err)
	}
	runContextCLI(t, root, dbFile, "refresh")

	for _, args := range [][]string{
		{"query", "--where", "file=multi.go", "--json"},
		{"query", "MultiLine", "--json"},
		{"symbols", "--json"},
	} {
		out := runContextCLI(t, root, dbFile, args...)
		var list symbolList
		if err := json.Unmarshal(out, &list); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if len(list.Symbols) != 1 {
			t.Fatalf("%v: got %+v", args, list.Symbols)
		}
		s := list.Symbols[0]
		if s.Name != "MultiLine" || s.Line != 3 || s.EndLine != 6 {
			t.Fatalf("%v: expected line=3 end_line=6, got %+v (raw=%s)", args, s, out)
		}
		if !strings.Contains(string(out), `"end_line":6`) {
			t.Fatalf("%v: JSON missing end_line: %s", args, out)
		}
	}

	// Zero EndLine must be omitted in JSON to preserve omitempty snapshots.
	raw, err := json.Marshal(codeSymbol{ID: "a.go:F:1", File: "a.go", Name: "F", Kind: "func", Line: 1})
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "end_line") {
		t.Fatalf("zero end_line was not omitted: %s", raw)
	}
}
