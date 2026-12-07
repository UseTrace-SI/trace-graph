package cli

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/UseTrace-SI/trace-graph/internal/graph"
)

// The JSON forms of def, neighbors and impact carry the stable symbol fields
// (id, name, kind, file, line, signature) and the text output is unchanged:
// each text line is exactly the same fields in the documented layout.
func TestDefNeighborsImpactTextAndJSON(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	path := filepath.Join(t.TempDir(), "graph.db")
	src := "package p\nfunc Alpha(){}\nfunc Beta(){\n\tAlpha()\n}\n"
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte(src), 0600); err != nil {
		t.Fatal(err)
	}
	runContextCLI(t, root, path, "refresh")
	resolved := !strings.HasPrefix(graph.Capabilities().Analyzer, "treesitter")

	var defs defReport
	if err := json.Unmarshal(runContextCLI(t, root, path, "def", "Alpha", "--json"), &defs); err != nil {
		t.Fatal(err)
	}
	if defs.Protocol != 1 || defs.Repo != root || len(defs.Definitions) != 1 {
		t.Fatalf("def --json: %+v", defs)
	}
	d := defs.Definitions[0]
	if d.ID != "main.go:Alpha:2" || d.Name != "Alpha" || d.Kind != "func" || d.File != "main.go" || d.Line != 2 || d.Signature == "" {
		t.Fatalf("def --json symbol: %+v", d)
	}
	if got, want := string(runContextCLI(t, root, path, "def", "Alpha")), fmt.Sprintf("%s:%d  [%s] %s\n", d.File, d.Line, d.Kind, d.Signature); got != want {
		t.Fatalf("def text changed: %q, want %q", got, want)
	}

	var neighbors neighborsReport
	if err := json.Unmarshal(runContextCLI(t, root, path, "neighbors", "Alpha", "--json"), &neighbors); err != nil {
		t.Fatal(err)
	}
	if neighbors.Protocol != 1 || neighbors.Repo != root || len(neighbors.Definitions) != 1 {
		t.Fatalf("neighbors --json: %+v", neighbors)
	}
	var text strings.Builder
	text.WriteString("definitions:\n")
	for _, d := range neighbors.Definitions {
		fmt.Fprintf(&text, "  %s:%d  %s\n", d.File, d.Line, d.Kind)
	}
	text.WriteString("callers (neighbors):\n")
	for _, c := range neighbors.Callers {
		fmt.Fprintf(&text, "  %s  %s:%d\n", c.Symbol, c.CallFile, c.CallLine)
	}
	if got := string(runContextCLI(t, root, path, "neighbors", "Alpha")); got != text.String() {
		t.Fatalf("neighbors text changed: %q, want %q", got, text.String())
	}
	if resolved {
		c := neighbors.Callers
		if len(c) != 1 || c[0].Symbol != "Beta" || c[0].Name != "Beta" || c[0].ID != "main.go:Beta:3" ||
			c[0].File != "main.go" || c[0].Line != 3 || c[0].Kind != "func" || c[0].Signature == "" ||
			c[0].CallFile != "main.go" || c[0].CallLine != 4 {
			t.Fatalf("neighbors callers: %+v", c)
		}
	}

	var impact impactReport
	if err := json.Unmarshal(runContextCLI(t, root, path, "impact", "Alpha", "--json"), &impact); err != nil {
		t.Fatal(err)
	}
	if impact.Protocol != 1 || impact.Symbol.ID != "main.go:Alpha:2" || impact.Symbol.Name != "Alpha" || impact.Symbol.Kind != "func" || impact.Symbol.File != "main.go" || impact.Symbol.Line != 2 || impact.Symbol.Signature == "" {
		t.Fatalf("impact --json root: %+v", impact.Symbol)
	}
	if resolved && (len(impact.Nodes) != 1 || impact.Nodes[0].ID != "main.go:Beta:3" || impact.Nodes[0].Name != "Beta" || impact.Nodes[0].Kind != "func" || impact.Nodes[0].File != "main.go" || impact.Nodes[0].Line != 3 || impact.Nodes[0].Distance != 1 || impact.Nodes[0].Via != "main.go:Alpha:2") {
		t.Fatalf("impact --json nodes: %+v", impact.Nodes)
	}
	impactText := string(runContextCLI(t, root, path, "impact", "Alpha"))
	if !strings.HasPrefix(impactText, fmt.Sprintf("callers of Alpha (main.go:2), indexed %d:\n", impact.IndexedAt)) {
		t.Fatalf("impact header changed: %q", impactText)
	}
	for _, n := range impact.Nodes {
		if line := fmt.Sprintf("  depth %d  %s:%d  %s [%s]\n", n.Distance, n.File, n.Line, n.Name, n.Kind); !strings.Contains(impactText, line) {
			t.Fatalf("impact text missing %q: %q", line, impactText)
		}
	}
}

// Empty lookups stay non-errors: text prints nothing (def) or the two empty
// sections (neighbors), and JSON keeps both lists as empty arrays.
func TestDefAndNeighborsJSONEmpty(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	path := filepath.Join(t.TempDir(), "graph.db")
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package p\nfunc Alpha(){}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runContextCLI(t, root, path, "refresh")
	if got := string(runContextCLI(t, root, path, "def", "Missing", "--json")); !strings.Contains(got, `"definitions":[]`) {
		t.Fatalf("empty def --json: %s", got)
	}
	if got := string(runContextCLI(t, root, path, "def", "Missing")); got != "" {
		t.Fatalf("empty def text: %q", got)
	}
	if got := string(runContextCLI(t, root, path, "neighbors", "Missing", "--json")); !strings.Contains(got, `"definitions":[]`) || !strings.Contains(got, `"callers":[]`) {
		t.Fatalf("empty neighbors --json: %s", got)
	}
	if got, want := string(runContextCLI(t, root, path, "neighbors", "Missing")), "definitions:\ncallers (neighbors):\n"; got != want {
		t.Fatalf("empty neighbors text: %q, want %q", got, want)
	}
}
