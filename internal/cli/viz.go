package cli

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

type vizNode struct {
	ID         string `json:"id"`
	Label      string `json:"label"`
	Group      string `json:"group"`
	File       string `json:"file,omitempty"`
	Kind       string `json:"kind,omitempty"`
	Line       int    `json:"line,omitempty"`
	Signature  string `json:"signature,omitempty"`
}

type vizEdge struct {
	Source      string `json:"source"`
	Target      string `json:"target"`
	Kind        string `json:"kind"`
	Resolution  string `json:"resolution,omitempty"`
}

type vizData struct {
	Repo       string    `json:"repo"`
	IndexedAt  int64     `json:"indexed_at"`
	Nodes      []vizNode `json:"nodes"`
	Edges      []vizEdge `json:"edges"`
}

const vizTemplate = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Trace Graph</title>
<style>
  html, body { margin: 0; padding: 0; height: 100%; font-family: system-ui, sans-serif; background: #0f172a; color: #e2e8f0; }
  #graph { width: 100vw; height: 100vh; display: block; }
  .toolbar { position: fixed; top: 12px; left: 12px; z-index: 10; background: rgba(15,23,42,0.9); padding: 10px; border-radius: 10px; box-shadow: 0 4px 12px rgba(0,0,0,0.4); display: flex; gap: 8px; align-items: center; }
  .toolbar input { padding: 6px 10px; border-radius: 6px; border: 1px solid #334155; background: #1e293b; color: #e2e8f0; width: 240px; }
  .toolbar button { padding: 6px 10px; border-radius: 6px; border: 1px solid #334155; background: #334155; color: #e2e8f0; cursor: pointer; }
  #details { position: fixed; top: 12px; right: 12px; width: 320px; max-height: 80vh; overflow: auto; background: rgba(15,23,42,0.92); padding: 12px; border-radius: 10px; box-shadow: 0 4px 12px rgba(0,0,0,0.4); font-size: 13px; }
  #details h3 { margin: 0 0 8px; font-size: 15px; }
  #details .row { margin: 4px 0; word-break: break-word; }
  .legend { position: fixed; bottom: 12px; left: 12px; background: rgba(15,23,42,0.9); padding: 8px 10px; border-radius: 10px; font-size: 12px; }
  .legend span { display: inline-block; width: 10px; height: 10px; border-radius: 50%; margin-right: 4px; vertical-align: middle; }
  line { stroke: #475569; stroke-opacity: 0.5; }
  circle { stroke: #0f172a; stroke-width: 1px; cursor: pointer; }
</style>
</head>
<body>
<div class="toolbar">
  <input id="search" type="search" placeholder="Search nodes..." />
  <button id="reset">Reset zoom</button>
</div>
<div id="details">Click a node for details.</div>
<svg id="graph"></svg>
<div class="legend">
  <span style="background:#60a5fa"></span>file
  <span style="background:#34d399"></span>symbol
</div>
<script src="https://cdn.jsdelivr.net/npm/d3@7"></script>
<script>
const DATA = __DATA__;
const svg = d3.select("#graph");
const width = window.innerWidth;
const height = window.innerHeight;
svg.attr("width", width).attr("height", height);
const root = svg.append("g");
const zoom = d3.zoom().scaleExtent([0.1, 8]).on("zoom", (e) => root.attr("transform", e.transform));
svg.call(zoom);

const nodes = DATA.nodes.map(d => Object.assign({}, d));
const nodeById = new Map(nodes.map(d => [d.id, d]));
const links = DATA.edges
  .filter(e => nodeById.has(e.source) && nodeById.has(e.target))
  .map(e => Object.assign({}, e));

const simulation = d3.forceSimulation(nodes)
  .force("link", d3.forceLink(links).id(d => d.id).distance(90))
  .force("charge", d3.forceManyBody().strength(-220))
  .force("center", d3.forceCenter(width / 2, height / 2))
  .force("collide", d3.forceCollide(14));

const linkSel = root.append("g").attr("class", "links")
  .selectAll("line").data(links).join("line")
  .attr("stroke-width", 1.2);

const nodeSel = root.append("g").attr("class", "nodes")
  .selectAll("circle").data(nodes).join("circle")
  .attr("r", d => d.group === "file" ? 9 : 5)
  .attr("fill", d => d.group === "file" ? "#60a5fa" : "#34d399")
  .call(d3.drag()
    .on("start", (e, d) => { if (!e.active) simulation.alphaTarget(0.3).restart(); d.fx = d.x; d.fy = d.y; })
    .on("drag", (e, d) => { d.fx = e.x; d.fy = e.y; })
    .on("end", (e, d) => { if (!e.active) simulation.alphaTarget(0); d.fx = null; d.fy = null; }));

nodeSel.on("click", (e, d) => {
  e.stopPropagation();
  const el = document.getElementById("details");
  el.innerHTML = "<h3>" + escapeHtml(d.label) + "</h3>" +
    "<div class='row'><b>Group:</b> " + escapeHtml(d.group) + "</div>" +
    (d.kind ? "<div class='row'><b>Kind:</b> " + escapeHtml(d.kind) + "</div>" : "") +
    (d.file ? "<div class='row'><b>File:</b> " + escapeHtml(d.file) + "</div>" : "") +
    (d.line ? "<div class='row'><b>Line:</b> " + d.line + "</div>" : "") +
    (d.signature ? "<div class='row'><b>Signature:</b> " + escapeHtml(d.signature) + "</div>" : "") +
    "<div class='row'><b>ID:</b> " + escapeHtml(d.id) + "</div>";
});

svg.on("click", () => {
  document.getElementById("details").innerHTML = "Click a node for details.";
});

simulation.on("tick", () => {
  linkSel.attr("x1", d => d.source.x).attr("y1", d => d.source.y)
        .attr("x2", d => d.target.x).attr("y2", d => d.target.y);
  nodeSel.attr("cx", d => d.x).attr("cy", d => d.y);
});

document.getElementById("search").addEventListener("input", (e) => {
  const q = e.target.value.toLowerCase();
  nodeSel.attr("opacity", d => {
    if (!q) return 1;
    return (d.label.toLowerCase().includes(q) || (d.file || "").toLowerCase().includes(q)) ? 1 : 0.12;
  });
  linkSel.attr("opacity", d => {
    if (!q) return 0.5;
    const s = (d.source.label || "").toLowerCase();
    const t = (d.target.label || "").toLowerCase();
    return (s.includes(q) || t.includes(q)) ? 0.5 : 0.05;
  });
});

document.getElementById("reset").addEventListener("click", () => {
  svg.transition().duration(300).call(zoom.transform, d3.zoomIdentity);
});

function escapeHtml(s) {
  return String(s).replace(/&/g, "&amp;").replace(/</g, "&lt;").replace(/>/g, "&gt;");
}
</script>
</body>
</html>
`

func vizCmd() *cobra.Command {
	var output string
	cmd := &cobra.Command{Use: "viz", Short: "Generate an interactive HTML visualization of the code graph", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Second)
		defer cancel()
		db, err := readIndex()
		if err != nil {
			return err
		}
		defer db.Close()
		data, err := loadVizData(ctx, db, repoPath)
		if err != nil {
			return err
		}
		payload, err := json.Marshal(data)
		if err != nil {
			return err
		}
		html := strings.Replace(vizTemplate, "__DATA__", string(payload), 1)
		if err := os.WriteFile(output, []byte(html), 0644); err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "wrote %s (%d nodes, %d edges)\n", output, len(data.Nodes), len(data.Edges))
		return nil
	}}
	cmd.Flags().StringVarP(&output, "output", "o", "./graph.html", "output HTML file")
	cmd.Flags().StringVar(&output, "out", "./graph.html", "output HTML file (alias)")
	cmd.Flags().StringVar(&output, "file", "./graph.html", "output HTML file (alias)")
	return cmd
}

func loadVizData(ctx context.Context, db *sql.DB, repo string) (vizData, error) {
	data := vizData{Repo: repo, Nodes: []vizNode{}, Edges: []vizEdge{}}
	var indexed int64
	if err := db.QueryRowContext(ctx, "SELECT indexed_at FROM repo_state WHERE repo=?", repo).Scan(&indexed); err != nil {
		return data, fmt.Errorf("index unavailable; run trace-graph refresh: %w", err)
	}
	data.IndexedAt = indexed

	rows, err := db.QueryContext(ctx, "SELECT id,file,name,kind,line,substr(COALESCE(signature,''),1,2048) FROM symbols WHERE repo=? ORDER BY file,line,id", repo)
	if err != nil {
		return data, err
	}
	defer rows.Close()
	fileNodes := map[string]bool{}
	nodeSet := map[string]bool{}
	for rows.Next() {
		var id, file, name, kind, signature string
		var line int
		if err := rows.Scan(&id, &file, &name, &kind, &line, &signature); err != nil {
			return data, err
		}
		if !fileNodes[file] {
			data.Nodes = append(data.Nodes, vizNode{ID: "file:" + file, Label: file, Group: "file", File: file})
			fileNodes[file] = true
		}
		data.Nodes = append(data.Nodes, vizNode{ID: id, Label: name, Group: "symbol", File: file, Kind: kind, Line: line, Signature: signature})
		nodeSet[id] = true
		data.Edges = append(data.Edges, vizEdge{Source: "file:" + file, Target: id, Kind: "contains"})
	}
	if err := rows.Err(); err != nil {
		return data, err
	}

	relRows, err := db.QueryContext(ctx, "SELECT COALESCE(t.from_id,''),COALESCE(t.to_id,''),COALESCE(t.resolution,'unresolved') FROM relations r LEFT JOIN relation_targets t ON t.relation_id=r.id WHERE r.repo=? AND r.kind='call'", repo)
	if err != nil {
		return data, err
	}
	defer relRows.Close()
	for relRows.Next() {
		var fromID, toID, resolution string
		if err := relRows.Scan(&fromID, &toID, &resolution); err != nil {
			return data, err
		}
		if fromID == "" || toID == "" {
			continue
		}
		if !nodeSet[fromID] || !nodeSet[toID] {
			continue
		}
		data.Edges = append(data.Edges, vizEdge{Source: fromID, Target: toID, Kind: "call", Resolution: resolution})
	}
	if err := relRows.Err(); err != nil {
		return data, err
	}
	return data, nil
}
