package cli

import (
	"fmt"
	"strings"
	"testing"
)

func TestDiagramByteBudgetKeepsValidText(t *testing.T) {
	data := vizData{Repo: "/repo"}
	for i := 0; i < 100; i++ {
		id := fmt.Sprintf("sym%d", i)
		data.Nodes = append(data.Nodes, vizNode{ID: id, Label: fmt.Sprintf("function_%03d_%s", i, strings.Repeat("x", 80)), Group: "symbol"})
		if i > 0 {
			data.Edges = append(data.Edges, vizEdge{Source: fmt.Sprintf("sym%d", i-1), Target: id, Kind: "call"})
		}
	}
	const budget = 512
	mermaid, truncated := renderMermaid(data, 100, budget)
	if !truncated || len(mermaid) > budget || !strings.HasPrefix(mermaid, "graph LR\n") {
		t.Fatalf("mermaid: truncated %v, %d bytes", truncated, len(mermaid))
	}
	dot, truncated := renderDOT(data, 100, budget)
	if !truncated || len(dot) > budget || !strings.HasPrefix(dot, "digraph trace_graph {\n") || !strings.HasSuffix(strings.TrimSpace(dot), "}") {
		t.Fatalf("dot: truncated %v, %d bytes", truncated, len(dot))
	}
	// A generous budget keeps every statement.
	full, truncated := renderMermaid(data, 100, 0)
	if truncated || !strings.Contains(full, "n99") {
		t.Fatalf("full mermaid: truncated %v", truncated)
	}
}
