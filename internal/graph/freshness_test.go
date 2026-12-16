package graph

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestFreshnessDetectsWorkingTreeChanges(t *testing.T) {
	r := newIncrementalRepo(t, map[string]string{
		"a.go": "package p\n\nfunc A() {}\n",
		"b.go": "package p\n\nfunc B() {}\n",
	})
	check := func() Freshness {
		t.Helper()
		f, err := CheckFreshness(context.Background(), r.root, r.db)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	if f := check(); f.State != FreshnessMissing {
		t.Fatalf("before indexing: %+v", f)
	}
	r.analyze()
	if f := check(); f.State != FreshnessFresh || f.IndexedAt == 0 {
		t.Fatalf("after indexing: %+v", f)
	}

	// Rewriting a file with identical content is not a change.
	r.write("a.go", "package p\n\nfunc A() {}\n")
	if f := check(); f.State != FreshnessFresh {
		t.Fatalf("identical rewrite: %+v", f)
	}

	r.write("a.go", "package p\n\nfunc A() { B() }\n")
	r.write("c.go", "package p\n\nfunc C() {}\n")
	if err := os.Remove(filepath.Join(r.root, "b.go")); err != nil {
		t.Fatal(err)
	}
	f := check()
	if f.State != FreshnessStale || f.Changed != 1 || f.Added != 1 || f.Removed != 1 || strings.Join(f.Paths, ",") != "a.go,b.go,c.go" {
		t.Fatalf("after edits: %+v", f)
	}
	// Non-source files do not make the index stale.
	r.analyze()
	r.write("notes.txt", "hello")
	if f := check(); f.State != FreshnessFresh {
		t.Fatalf("non-source file: %+v", f)
	}
}

func TestFreshnessCutShortIsUnknown(t *testing.T) {
	r := newIncrementalRepo(t, map[string]string{"a.go": "package p\n"})
	r.analyze()
	ctx, cancel := context.WithDeadline(context.Background(), time.Now().Add(-time.Second))
	defer cancel()
	f, err := CheckFreshness(ctx, r.root, r.db)
	if err != nil || f.State != FreshnessUnknown || f.Reason == "" {
		t.Fatalf("expired check: %+v %v", f, err)
	}
}

func TestFreshnessDetectsTSConfigChanges(t *testing.T) {
	r := newIncrementalRepo(t, map[string]string{
		"tsconfig.json": `{"compilerOptions":{"baseUrl":".","paths":{"@/*":["src/*"]}}}`,
		"src/util.ts":   "export function helper() { return 1 }\n",
		"src/app.ts":    "import { helper } from '@/util'\nexport function run() { return helper() }\n",
	})
	check := func() Freshness {
		t.Helper()
		f, err := CheckFreshness(context.Background(), r.root, r.db)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	r.analyze()
	if f := check(); f.State != FreshnessFresh {
		t.Fatalf("initial freshness: %+v", f)
	}

	// Editing tsconfig.json alone (without touching any .ts file) must report stale.
	r.write("tsconfig.json", `{"compilerOptions":{"baseUrl":".","paths":{"@/*":["lib/*"]}}}`)
	if f := check(); f.State != FreshnessStale || !strings.Contains(f.Reason, "TypeScript") {
		t.Fatalf("tsconfig.json edit did not trigger stale: %+v", f)
	}
	r.analyze()
	if f := check(); f.State != FreshnessFresh {
		t.Fatalf("after re-index following tsconfig edit: %+v", f)
	}
}

func TestFreshnessDetectsGoDirectoryChanges(t *testing.T) {
	if !goTypesEnabled {
		t.Skip("no Go type pass in this build")
	}
	r := newIncrementalRepo(t, map[string]string{
		".gitignore": "a/hidden_gen.go\n",
		"go.mod":     "module m\n",
		"a/a.go":     "package a\nfunc A() {}\n",
		"main.go":    "package main\nimport \"m/a\"\nfunc Use() { a.A() }\n",
	})
	if out, err := exec.Command("git", "-C", r.root, "init", "-q").CombinedOutput(); err != nil {
		t.Fatalf("git init: %s %v", out, err)
	}
	check := func() Freshness {
		t.Helper()
		f, err := CheckFreshness(context.Background(), r.root, r.db)
		if err != nil {
			t.Fatal(err)
		}
		return f
	}
	r.analyze()
	if f := check(); f.State != FreshnessFresh {
		t.Fatalf("initial freshness: %+v", f)
	}
	r.write("a/hidden_gen.go", "package a\nfunc Hidden() {}\n")
	if f := check(); f.State != FreshnessStale || !strings.Contains(f.Reason, "Go package directories") {
		t.Fatalf("added ignored Go file did not trigger stale: %+v", f)
	}
	r.analyze()
	if f := check(); f.State != FreshnessFresh {
		t.Fatalf("after re-index: %+v", f)
	}
	if err := os.Remove(filepath.Join(r.root, "a", "hidden_gen.go")); err != nil {
		t.Fatal(err)
	}
	if f := check(); f.State != FreshnessStale {
		t.Fatalf("removed ignored Go file did not trigger stale: %+v", f)
	}
}

func TestFreshnessMarksIncompleteGoTypePassStale(t *testing.T) {
	r := newIncrementalRepo(t, map[string]string{
		"go.mod":  "module m\n",
		"main.go": "package main\nfunc A() {}\n",
	})
	r.analyze()
	f, err := CheckFreshness(context.Background(), r.root, r.db)
	if err != nil {
		t.Fatal(err)
	}
	if f.State != FreshnessFresh {
		t.Fatalf("initial freshness: %+v", f)
	}
	if _, err := r.db.Exec("UPDATE repo_resolution SET complete=0 WHERE repo=?", r.root); err != nil {
		t.Fatal(err)
	}
	f, err = CheckFreshness(context.Background(), r.root, r.db)
	if err != nil {
		t.Fatal(err)
	}
	if f.State != FreshnessStale || !strings.Contains(f.Reason, "Go type checking was partial") {
		t.Fatalf("incomplete Go type pass should be stale with reason, got %+v", f)
	}
	r.analyze()
	f, err = CheckFreshness(context.Background(), r.root, r.db)
	if err != nil {
		t.Fatal(err)
	}
	if f.State != FreshnessFresh {
		t.Fatalf("expected fresh after re-analyze, got %+v", f)
	}
}
