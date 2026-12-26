package cli

import (
	"encoding/json"
	"os"
	"path"
	"path/filepath"
	"sort"
	"strings"
	"testing"

	"github.com/UseTrace-SI/trace-graph/internal/graph"
	"github.com/UseTrace-SI/trace-graph/internal/store"
)

// deadCodeIn indexes a repository and returns the confidence and reason of
// everything dead-code lists in it, by directory and name.
func deadCodeIn(t *testing.T, files map[string]string) (confidence, reason map[string]string) {
	t.Helper()
	if !strings.HasPrefix(graph.Capabilities().Analyzer, "inventory") {
		t.Skip("the tree-sitter build resolves no calls")
	}
	root := t.TempDir()
	compareTestGit(t, root, "init", "-q")
	for name, text := range files {
		path := filepath.Join(root, name)
		if err := os.MkdirAll(filepath.Dir(path), 0700); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	if out, err := runTests(t, root, "refresh"); err != nil {
		t.Fatal(out, err)
	}
	out, err := runTests(t, root, "inspect", "dead-code", "--all", "--json")
	if err != nil {
		t.Fatal(err)
	}
	var report deadCodeReport
	if err := json.Unmarshal([]byte(out), &report); err != nil {
		t.Fatal(err)
	}
	confidence, reason = map[string]string{}, map[string]string{}
	for _, s := range report.Symbols {
		name := path.Dir(s.File) + "." + s.Name
		confidence[name], reason[name] = s.Confidence, s.Reason
	}
	return confidence, reason
}

func wantDeadCode(t *testing.T, got map[string]string, want string) {
	t.Helper()
	var list []string
	for name, confidence := range got {
		list = append(list, name+":"+confidence)
	}
	sort.Strings(list)
	if text := strings.Join(list, " "); text != want {
		t.Errorf("dead code:\n got %s\nwant %s", text, want)
	}
}

// A type needs the methods of an interface even when nothing calls them.
func TestDeadCodeKeepsMethodsThatInterfacesDeclare(t *testing.T) {
	confidence, reason := deadCodeIn(t, map[string]string{
		"go.mod": "module example.com/a\n\ngo 1.24\n",
		"p/node.go": `package p

type Node interface{ isNode() }

type Leaf struct{}

func (Leaf) isNode() {}

func (Leaf) unused() {}
`,
		"p/more.go": `package p

type box struct{}

func (box) constrained() {}
func (box) unnamed()     {}

func Use[T interface{ constrained() }](v T, w interface{ unnamed() }) {}
`,
		// The same name in another package is another method.
		"q/q.go": "package q\n\ntype T struct{}\n\nfunc (T) isNode() {}\n",
	})
	wantDeadCode(t, confidence, "p.constrained:low p.isNode:low p.unnamed:low p.unused:high q.isNode:high")
	if !strings.Contains(reason["p.constrained"], "interface") {
		t.Errorf("reason: %q", reason["p.constrained"])
	}
}

// The type of a value from a dependency is unknown, so what is called or
// passed on through it is unknown as well.
func TestDeadCodeAllowsForUsesOfUnknownTarget(t *testing.T) {
	confidence, _ := deadCodeIn(t, map[string]string{
		"go.mod": "module example.com/a\n\ngo 1.24\n",
		"p/p.go": `package p

import "example.org/dep"

type job struct{}

func (*job) run()    {}
func (*job) stop()   {}
func (*job) unused() {}

func All() {
	for _, j := range dep.List[*job]() {
		j.run()
		dep.Defer(j.stop)
	}
}
`,
	})
	wantDeadCode(t, confidence, "p.run:low p.stop:low p.unused:high")
}

func TestDeadCodeInNestedModules(t *testing.T) {
	files := map[string]string{
		"backend/go.mod":          "module example.com/backend\n\ngo 1.24\n",
		"backend/internal/x/x.go": "package x\n\nfunc Used() {}\n\nfunc Passed() {}\n\nfunc Unused() {}\n\nfunc unused() {}\n",
		"backend/cmd/main.go": `package main

import "example.com/backend/internal/x"

func main() {
	x.Used()
	start(x.Passed)
}

func start(f func()) { f() }
`,
	}
	confidence, _ := deadCodeIn(t, files)
	wantDeadCode(t, confidence, "backend/internal/x.Unused:high backend/internal/x.unused:high")

	// A file that is not type-checked here may use either function.
	files["backend/cmd/other.go"] = "//go:build never\n\npackage main\n"
	confidence, reason := deadCodeIn(t, files)
	wantDeadCode(t, confidence, "backend/internal/x.Unused:low backend/internal/x.unused:high")
	if !strings.Contains(reason["backend/internal/x.Unused"], "nested module") {
		t.Errorf("reason: %q", reason["backend/internal/x.Unused"])
	}

	// Without a go.mod no import can be resolved.
	delete(files, "backend/go.mod")
	delete(files, "backend/cmd/other.go")
	confidence, _ = deadCodeIn(t, files)
	wantDeadCode(t, confidence, "backend/internal/x.Passed:low backend/internal/x.Unused:low backend/internal/x.Used:low backend/internal/x.unused:high")
}

// Above its source budget the type pass is skipped, which leaves calls
// through values unresolved. Nothing is certain then.
func TestDeadCodeIsUncertainWithoutTypeChecking(t *testing.T) {
	if !strings.HasPrefix(graph.Capabilities().Analyzer, "inventory") {
		t.Skip("the tree-sitter build resolves no calls")
	}
	root, write := testsRepo(t)
	write("ship/old.go", "package ship\n\nfunc old() {}\n")
	if _, err := runTests(t, root, "refresh"); err != nil {
		t.Fatal(err)
	}
	if out, err := runTests(t, root, "inspect", "dead-code"); err != nil || !strings.Contains(out, "old") {
		t.Fatalf("type-checked: %v\n%s", err, out)
	}
	db, err := store.Open(filepath.Join(root, ".trace", "graph", "graph.db"))
	if err != nil {
		t.Fatal(err)
	}
	// TestGoTypesSourceBudgetKeepsSyntaxEvidence shows that this is the record.
	_, err = db.Exec(`UPDATE repo_resolution SET complete=1,detail=json_set(detail,'$.status','skipped')`)
	db.Close()
	if err != nil {
		t.Fatal(err)
	}
	out, err := runTests(t, root, "inspect", "dead-code", "--all", "--json")
	if err != nil || strings.Contains(out, `"confidence":"high"`) || !strings.Contains(out, "type checking was skipped") {
		t.Errorf("not type-checked: %v\n%s", err, out)
	}
}

// A file that is being edited may not parse. What it names can be in use.
func TestDeadCodeAllowsForFilesWithSyntaxErrors(t *testing.T) {
	confidence, reason := deadCodeIn(t, map[string]string{
		"go.mod": "module example.com/a\n\ngo 1.24\n",
		"internal/x/x.go": `package x

type T struct{}

func (T) stop() {}
func Used()     {}
func Unused()   {}
func helper()   {}
func alone()    {}
`,
		"internal/x/broken.go": `package x

// alone is only named in a comment.
func (t T) declared() {
	helper()
	t.stop()
	if {
}
`,
		"cmd/main.go": "package main\n\nimport \"example.com/a/internal/x\"\n\nfunc main() {\n\tx.Used(\n}\n",
		// An unexported name in another package is another function.
		"q/q.go": "package q\n\nfunc helper() {}\n",
	})
	wantDeadCode(t, confidence, "internal/x.Unused:high internal/x.Used:low internal/x.alone:high internal/x.declared:high internal/x.helper:low internal/x.stop:low q.helper:high")
	if !strings.Contains(reason["internal/x.helper"], "syntax error") {
		t.Errorf("reason: %q", reason["internal/x.helper"])
	}
}

func TestDeadCodeOutsideGoWorkspace(t *testing.T) {
	confidence, reason := deadCodeIn(t, map[string]string{
		"go.work":               "use .\n",
		"go.mod":                "module example.com/shop\n",
		"internal/cart/cart.go": "package cart\nfunc Price() {}\nfunc idle() {}\n",
		"legacy/go.mod":         "module example.com/shop/legacy\n",
		"legacy/main.go":        "package main\nimport \"example.com/shop/internal/cart\"\nfunc main() { cart.Price() }\nfunc local() {}\n",
	})
	wantDeadCode(t, confidence, "internal/cart.Price:low internal/cart.idle:high legacy.local:low")
	if !strings.Contains(reason["legacy.local"], "workspace") {
		t.Errorf("reason: %q", reason["legacy.local"])
	}
}
