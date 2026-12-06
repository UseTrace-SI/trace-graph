//go:build !treesitter

package graph

import (
	"testing"
)

// The per-file analyzer and the package-wide type pass enumerate closure and
// initializer calls identically, so the type pass attaches typed targets to
// the same relation IDs, and a method used as a value through a local
// variable gets a typed reference edge.
func TestClosureAndInitializerCallsAreTypeChecked(t *testing.T) {
	src := `package p

type T struct{}

func (t *T) handle() {}

func target() int { return 1 }

func wrap(f func()) { f() }

func Outer(t *T) {
	defer func() { target() }()
	wrap(func() { target() })
	local := t
	wrap(local.handle)
}

var value = target()

var _ = target()
`
	db, root := goTypeFixture(t, map[string]string{"go.mod": "module example.com/p\n\ngo 1.22\n", "p.go": src})
	calls := goEdges(t, db, root, "call")
	for key, want := range map[string]goEdge{
		"Outer->target@12":  {"typed", "p.go:target:7"},
		"Outer->target@13":  {"typed", "p.go:target:7"},
		"value->target@18":  {"typed", "p.go:target:7"},
		"(init)->target@20": {"typed", "p.go:target:7"},
	} {
		if got := calls[key]; got != want {
			t.Errorf("%s = %+v, want %+v (all: %v)", key, got, want, calls)
		}
	}
	// local.handle: syntax evidence follows local := t to *T.
	refs := goEdges(t, db, root, "reference")
	if got := refs["Outer->handle@15"]; got.target != "p.go:handle:5" {
		t.Errorf("method value reference = %+v (all: %v)", got, refs)
	}
}

// A method value whose receiver only the type checker knows (a factory
// result) gets a reference edge from the type pass, rebuilt without
// duplicates on every pass.
func TestTypedMethodValueReference(t *testing.T) {
	src := `package p

type T struct{}

func (t *T) handle() {}

func newT() *T { return &T{} }

func wrap(f func()) { f() }

func Outer() {
	wrap(newT().handle)
}
`
	db, root := goTypeFixture(t, map[string]string{"go.mod": "module example.com/p\n\ngo 1.22\n", "p.go": src})
	count := func() int {
		t.Helper()
		var n int
		if err := db.QueryRow("SELECT count(*) FROM relations r JOIN relation_targets t ON t.relation_id=r.id WHERE r.repo=? AND t.hint=? AND t.to_id IS NOT NULL", root, goMethodValueHint).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	refs := goEdges(t, db, root, "reference")
	if got := refs["Outer->handle@12"]; got.target != "p.go:handle:5" || got.resolution != "typed" {
		t.Fatalf("typed method value reference = %+v (all: %v)", got, refs)
	}
	if n := count(); n != 1 {
		t.Fatalf("%d typed references", n)
	}
	revisionTestWrite(t, root, "q.go", "package p\n\nfunc Other() {}\n")
	if _, err := AnalyzeRepo(root, db); err != nil {
		t.Fatal(err)
	}
	if n := count(); n != 1 {
		t.Fatalf("%d typed references after a second pass", n)
	}
}
