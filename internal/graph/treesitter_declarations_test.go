//go:build treesitter

package graph

import (
	"os"
	"path/filepath"
	"testing"

	"github.com/UseTrace-SI/trace-graph/internal/store"
)

// Any node kind containing "function" or "method" used to become a
// declaration named after its first identifier-like child. Call sites
// (method_invocation, generic_function), types (function_type) and
// parameters (arrow functions, Ruby method_parameters and C return types)
// became fake symbols, and same-name ones on one line collided, failing the
// whole index. Java calls were never recorded because extraction stopped at
// every invocation.
func TestRegressionTreeSitterCallSitesAndTypesAreNotDeclarations(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	files := map[string]string{
		"Builder.java": "class Builder {\n  String build(StringBuilder sb, String a, String b) {\n    return sb.append(a).append(b).toString();\n  }\n}\n",
		"chain.js":     "function chain(xs) {\n  return xs.map(x => x).filter(x => x);\n}\n",
		"types.ts":     "function apply(f: () => Result, g: () => Result): void {}\n",
		"conv.rs":      "fn conv(a: &str, b: &str) -> u32 {\n  into::<u32>(a) + into::<u32>(b)\n}\n",
		"greet.rb":     "def greet(name, punctuation)\n  name\nend\n",
		"make.c":       "typedef int Foo;\nFoo make(void) { return 0; }\n",
	}
	for name, src := range files {
		if err := os.WriteFile(filepath.Join(root, name), []byte(src), 0600); err != nil {
			t.Fatal(err)
		}
	}
	db, err := store.Open(filepath.Join(t.TempDir(), "graph.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := AnalyzeRepo(root, db); err != nil {
		t.Fatalf("call sites collided as declarations: %v", err)
	}
	count := func(query string, args ...any) int {
		t.Helper()
		var n int
		if err := db.QueryRow(query, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	for name, want := range map[string]int{
		"Builder": 1, "build": 1, "chain": 1, "apply": 1, "conv": 1, "greet": 1, "make": 1,
		"append": 0, "toString": 0, "x": 0, "Result": 0, "into": 0, "name": 0, "Foo": 0,
	} {
		if got := count("SELECT count(*) FROM symbols WHERE repo=? AND name=?", root, name); got != want {
			t.Errorf("%s: %d symbols, want %d", name, got, want)
		}
	}
	if got := count("SELECT count(*) FROM relations WHERE repo=? AND from_symbol='build' AND to_symbol IN ('append','toString')", root); got < 2 {
		t.Errorf("Java invocations were not observed as calls: %d", got)
	}
}

func TestTreeSitterCFuncBodyHashAndCalls(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	cFile := filepath.Join(root, "app.c")
	if err := os.WriteFile(cFile, []byte("int helper(void) { return 1; }\nint entry(void) { return helper(); }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(t.TempDir(), "graph.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := AnalyzeRepo(root, db); err != nil {
		t.Fatal(err)
	}
	var calls int
	if err := db.QueryRow("SELECT count(*) FROM relations WHERE repo=? AND from_symbol='entry' AND to_symbol='helper' AND kind='call'", root).Scan(&calls); err != nil || calls != 1 {
		t.Fatalf("C function body call not extracted: calls=%d err=%v", calls, err)
	}
	var hash1 []byte
	if err := db.QueryRow("SELECT sc.source_hash FROM symbol_content sc JOIN symbols s ON s.id=sc.symbol_id WHERE s.repo=? AND s.name='entry'", root).Scan(&hash1); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(cFile, []byte("int helper(void) { return 1; }\nint entry(void) { return helper() + 42; }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := AnalyzeRepo(root, db); err != nil {
		t.Fatal(err)
	}
	var hash2 []byte
	if err := db.QueryRow("SELECT sc.source_hash FROM symbol_content sc JOIN symbols s ON s.id=sc.symbol_id WHERE s.repo=? AND s.name='entry'", root).Scan(&hash2); err != nil {
		t.Fatal(err)
	}
	if string(hash1) == string(hash2) {
		t.Fatalf("C function body edit did not change content hash")
	}
}

func TestTreeSitterTypeScriptAliasesResolveModuleImports(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	revisionTestWrite(t, root, "tsconfig.json", `{"extends":"example/tsconfig","compilerOptions":{"baseUrl":".","paths":{"@trace/*":["src/*"]}}}`)
	revisionTestWrite(t, root, "src/catalog.ts", "export function load() {}\n")
	revisionTestWrite(t, root, "client.ts", "import { load } from '@trace/catalog';\nexport function run() { load(); }\n")
	db, err := store.Open(filepath.Join(t.TempDir(), "graph.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := AnalyzeRepo(root, db); err != nil {
		t.Fatal(err)
	}
	var module, resolution string
	if err := db.QueryRow(`SELECT r.to_symbol,t.resolution FROM relations r JOIN relation_targets t ON t.relation_id=r.id
		WHERE r.repo=? AND r.file='client.ts' AND r.kind='import'`, root).Scan(&module, &resolution); err != nil ||
		module != "src/catalog.ts" || resolution != "module" {
		t.Fatalf("alias import resolved to %q (%s): %v", module, resolution, err)
	}
}
