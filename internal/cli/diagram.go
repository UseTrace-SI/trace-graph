package cli

import (
	"fmt"
	"strings"
)

// diagramFormats are the text diagram formats viz and graph_diagram render.
var diagramFormats = map[string]bool{"mermaid": true, "dot": true}

// diagramLabel shortens a node label so one long signature cannot dominate
// the output.
func diagramLabel(label string) string {
	label = strings.ReplaceAll(label, "\r", " ")
	label = strings.ReplaceAll(label, "\n", " ")
	if len(label) > 120 {
		label = label[:117] + "..."
	}
	return label
}

// diagramSelection picks the nodes and edges a diagram renders. Nodes are
// taken in index order up to limit; an edge is kept only when both ends are
// selected, and at most 4*limit edges are kept. truncated reports whether
// anything was dropped.
func diagramSelection(data vizData, limit int) (nodes []vizNode, edges []vizEdge, truncated bool) {
	if limit < 1 {
		limit = 1
	}
	nodeSet := map[string]bool{}
	for _, n := range data.Nodes {
		if len(nodes) >= limit {
			truncated = true
			break
		}
		nodes = append(nodes, n)
		nodeSet[n.ID] = true
	}
	maxEdges := 4 * limit
	for _, e := range data.Edges {
		if len(edges) >= maxEdges {
			truncated = true
			break
		}
		if !nodeSet[e.Source] || !nodeSet[e.Target] {
			continue
		}
		edges = append(edges, e)
	}
	return nodes, edges, truncated
}

// renderMermaid renders a flowchart. maxBytes above zero stops adding
// statements before the diagram would exceed it, and reports truncation.
func renderMermaid(data vizData, limit, maxBytes int) (string, bool) {
	nodes, edges, truncated := diagramSelection(data, limit)
	ids := make(map[string]string, len(nodes))
	lines := []string{"graph LR"}
	for i, n := range nodes {
		id := fmt.Sprintf("n%d", i)
		ids[n.ID] = id
		label := strings.ReplaceAll(diagramLabel(n.Label), `"`, `'`)
		lines = append(lines, fmt.Sprintf(`  %s["%s"]`, id, label))
	}
	for _, e := range edges {
		line := fmt.Sprintf("  %s --> %s", ids[e.Source], ids[e.Target])
		if e.Kind != "contains" {
			line = fmt.Sprintf("  %s -->|%s| %s", ids[e.Source], e.Kind, ids[e.Target])
		}
		lines = append(lines, line)
	}
	text := strings.Join(lines, "\n") + "\n"
	if maxBytes > 0 && len(text) > maxBytes {
		// Drop whole lines from the end until the diagram fits.
		for len(lines) > 1 && len(strings.Join(lines, "\n"))+1 > maxBytes {
			lines = lines[:len(lines)-1]
			truncated = true
		}
		text = strings.Join(lines, "\n") + "\n"
	}
	return text, truncated
}

// renderDOT renders a Graphviz digraph. maxBytes behaves as in
// renderMermaid.
func renderDOT(data vizData, limit, maxBytes int) (string, bool) {
	nodes, edges, truncated := diagramSelection(data, limit)
	ids := make(map[string]string, len(nodes))
	lines := []string{"digraph trace_graph {", "  rankdir=LR;"}
	for i, n := range nodes {
		id := fmt.Sprintf("n%d", i)
		ids[n.ID] = id
		shape := "ellipse"
		if n.Group == "file" {
			shape = "box"
		}
		lines = append(lines, fmt.Sprintf("  %s [label=%q, shape=%s];", id, diagramLabel(n.Label), shape))
	}
	for _, e := range edges {
		lines = append(lines, fmt.Sprintf("  %s -> %s [label=%q];", ids[e.Source], ids[e.Target], e.Kind))
	}
	lines = append(lines, "}")
	text := strings.Join(lines, "\n") + "\n"
	if maxBytes > 0 && len(text) > maxBytes {
		// Keep the closing brace: drop the last statement before it.
		for len(lines) > 3 && len(strings.Join(lines, "\n"))+1 > maxBytes {
			lines = append(lines[:len(lines)-2], lines[len(lines)-1])
			truncated = true
		}
		text = strings.Join(lines, "\n") + "\n"
	}
	return text, truncated
}

// renderDiagram dispatches on format.
func renderDiagram(data vizData, format string, limit, maxBytes int) (string, bool, error) {
	switch format {
	case "mermaid":
		text, truncated := renderMermaid(data, limit, maxBytes)
		return text, truncated, nil
	case "dot":
		text, truncated := renderDOT(data, limit, maxBytes)
		return text, truncated, nil
	default:
		return "", false, fmt.Errorf("unsupported diagram format %q (want mermaid or dot)", format)
	}
}
