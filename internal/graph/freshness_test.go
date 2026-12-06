package graph

import (
	"context"
	"os"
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
