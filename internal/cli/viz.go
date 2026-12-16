package cli

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/UseTrace-SI/trace-graph/internal/graph"
	"github.com/spf13/cobra"
)

type vizNode struct {
	ID        string `json:"id"`
	Label     string `json:"label"`
	Group     string `json:"group"`
	File      string `json:"file,omitempty"`
	Kind      string `json:"kind,omitempty"`
	Line      int    `json:"line,omitempty"`
	Signature string `json:"signature,omitempty"`
}

type vizEdge struct {
	Source     string `json:"source"`
	Target     string `json:"target"`
	Kind       string `json:"kind"`
	Resolution string `json:"resolution,omitempty"`
}

type vizData struct {
	Repo            string    `json:"repo"`
	IndexedAt       int64     `json:"indexed_at"`
	Nodes           []vizNode `json:"nodes"`
	Edges           []vizEdge `json:"edges"`
	UnresolvedCalls int       `json:"-"`
}

const vizTemplate = `<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; script-src 'unsafe-inline'; style-src 'unsafe-inline';">
<meta name="viewport" content="width=device-width, initial-scale=1">
<title>Trace Graph</title>
<style>
  html, body { margin: 0; padding: 0; height: 100%; font-family: system-ui, sans-serif; background: #0f172a; color: #e2e8f0; overflow: hidden; }
  #graph { width: 100vw; height: 100vh; display: block; cursor: grab; }
  .toolbar { position: fixed; top: 12px; left: 12px; z-index: 10; background: rgba(15,23,42,0.9); padding: 10px; border-radius: 10px; box-shadow: 0 4px 12px rgba(0,0,0,0.4); display: flex; gap: 8px; align-items: center; }
  .toolbar input { padding: 6px 10px; border-radius: 6px; border: 1px solid #334155; background: #1e293b; color: #e2e8f0; width: 240px; }
  .toolbar button { padding: 6px 10px; border-radius: 6px; border: 1px solid #334155; background: #334155; color: #e2e8f0; cursor: pointer; }
  #details { position: fixed; top: 12px; right: 12px; width: 320px; max-height: 80vh; overflow: auto; background: rgba(15,23,42,0.92); padding: 12px; border-radius: 10px; box-shadow: 0 4px 12px rgba(0,0,0,0.4); font-size: 13px; }
  #details h3 { margin: 0 0 8px; font-size: 15px; }
  #details .row { margin: 4px 0; word-break: break-word; }
  .legend { position: fixed; bottom: 12px; left: 12px; background: rgba(15,23,42,0.9); padding: 8px 10px; border-radius: 10px; font-size: 12px; }
  .legend span { display: inline-block; width: 10px; height: 10px; border-radius: 50%; margin-right: 4px; vertical-align: middle; }
  line { stroke: #475569; stroke-opacity: 0.5; stroke-width: 1.2; }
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
<script>
const DATA = __DATA__;
const ns = "http://www.w3.org/2000/svg";
const svg = document.getElementById("graph");
const width = window.innerWidth || 1280;
const height = window.innerHeight || 800;
svg.setAttribute("viewBox", "0 0 " + width + " " + height);
const root = document.createElementNS(ns, "g");
svg.appendChild(root);

const nodes = DATA.nodes.map((d, idx) => {
  const angle = (2 * Math.PI * idx) / Math.max(DATA.nodes.length, 1);
  const radius = Math.min(width, height) * (d.group === "file" ? 0.24 : 0.42);
  return Object.assign({ x: width / 2 + radius * Math.cos(angle), y: height / 2 + radius * Math.sin(angle), vx: 0, vy: 0 }, d);
});
const nodeById = new Map(nodes.map(d => [d.id, d]));
const links = DATA.edges
  .filter(e => nodeById.has(e.source) && nodeById.has(e.target))
  .map(e => Object.assign({ s: nodeById.get(e.source), t: nodeById.get(e.target) }, e));

for (let iter = 0; iter < 60 && nodes.length <= 800; iter++) {
  for (const e of links) {
    const dx = e.t.x - e.s.x, dy = e.t.y - e.s.y;
    const dist = Math.hypot(dx, dy) || 1;
    const force = (dist - 80) * 0.05;
    e.s.vx += (dx / dist) * force; e.s.vy += (dy / dist) * force;
    e.t.vx -= (dx / dist) * force; e.t.vy -= (dy / dist) * force;
  }
  for (const n of nodes) {
    n.vx += (width / 2 - n.x) * 0.01;
    n.vy += (height / 2 - n.y) * 0.01;
    n.x += n.vx * 0.5; n.y += n.vy * 0.5;
    n.vx *= 0.6; n.vy *= 0.6;
  }
}

const linkEls = links.map(l => {
  const el = document.createElementNS(ns, "line");
  el.setAttribute("x1", l.s.x); el.setAttribute("y1", l.s.y);
  el.setAttribute("x2", l.t.x); el.setAttribute("y2", l.t.y);
  root.appendChild(el);
  return { el, l };
});

function showDetails(d) {
  const details = document.getElementById("details");
  details.textContent = "";
  const addRow = (label, value) => {
    if (!value && value !== 0) return;
    const row = document.createElement("div");
    row.className = "row";
    const b = document.createElement("b");
    b.textContent = label + ": ";
    row.appendChild(b);
    row.appendChild(document.createTextNode(String(value)));
    details.appendChild(row);
  };
  const h = document.createElement("h3");
  h.textContent = d.label;
  details.appendChild(h);
  addRow("Group", d.group);
  addRow("Kind", d.kind);
  addRow("File", d.file);
  addRow("Line", d.line || "");
  addRow("Signature", d.signature);
  addRow("ID", d.id);
}

const nodeEls = nodes.map(n => {
  const el = document.createElementNS(ns, "circle");
  el.setAttribute("cx", n.x); el.setAttribute("cy", n.y);
  el.setAttribute("r", n.group === "file" ? 9 : 5);
  el.setAttribute("fill", n.group === "file" ? "#60a5fa" : "#34d399");
  el.addEventListener("click", (ev) => { ev.stopPropagation(); showDetails(n); });
  root.appendChild(el);
  return { el, n };
});

let tx = 0, ty = 0, scale = 1, dragging = false, lx = 0, ly = 0;
const applyTransform = () => root.setAttribute("transform", "translate(" + tx + "," + ty + ") scale(" + scale + ")");
svg.addEventListener("mousedown", (e) => { dragging = true; lx = e.clientX; ly = e.clientY; });
window.addEventListener("mousemove", (e) => { if (!dragging) return; tx += e.clientX - lx; ty += e.clientY - ly; lx = e.clientX; ly = e.clientY; applyTransform(); });
window.addEventListener("mouseup", () => { dragging = false; });
svg.addEventListener("wheel", (e) => { e.preventDefault(); const f = e.deltaY < 0 ? 1.1 : 0.9; scale = Math.min(8, Math.max(0.1, scale * f)); applyTransform(); }, { passive: false });
svg.addEventListener("click", () => { document.getElementById("details").textContent = "Click a node for details."; });
document.getElementById("reset").addEventListener("click", () => { tx = 0; ty = 0; scale = 1; applyTransform(); });
document.getElementById("search").addEventListener("input", (e) => {
  const q = e.target.value.toLowerCase();
  for (const item of nodeEls) {
    const match = !q || item.n.label.toLowerCase().includes(q) || (item.n.file || "").toLowerCase().includes(q);
    item.el.setAttribute("opacity", match ? "1" : "0.12");
  }
  for (const item of linkEls) {
    const s = (item.l.s.label || "").toLowerCase(), t = (item.l.t.label || "").toLowerCase();
    item.el.setAttribute("opacity", (!q || s.includes(q) || t.includes(q)) ? "0.5" : "0.05");
  }
});
</script>
</body>
</html>
`

func vizCmd() *cobra.Command {
	var output, format string
	var limit int
	cmd := &cobra.Command{Use: "viz", Short: "Export the code graph as HTML, Mermaid or DOT", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, args []string) error {
		format = strings.ToLower(strings.TrimSpace(format))
		if format != "html" && !diagramFormats[format] {
			return fmt.Errorf("unsupported format %q (want html, mermaid or dot)", format)
		}
		if limit < 1 || limit > 1000 {
			return fmt.Errorf("limit must be 1-1000")
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Second)
		defer cancel()
		db, err := readIndex(ctx)
		if err != nil {
			return err
		}
		defer db.Close()
		data, err := loadVizData(ctx, db, repoPath)
		if err != nil {
			return err
		}
		if format != "html" {
			// Text diagrams default to stdout; an explicit output flag
			// still writes a file.
			out := output
			if !cmd.Flags().Changed("output") && !cmd.Flags().Changed("out") && !cmd.Flags().Changed("file") {
				out = "-"
			}
			text, truncated, err := renderDiagram(data, format, limit, 0)
			if err != nil {
				return err
			}
			if out == "" || out == "-" {
				_, err = io.WriteString(cmd.OutOrStdout(), text)
				return err
			}
			if err := os.MkdirAll(filepath.Dir(out), 0700); err != nil {
				return err
			}
			if err := writeFileAtomic(out, []byte(text), 0600); err != nil {
				return err
			}
			fmt.Fprintf(cmd.OutOrStdout(), "wrote %s (%s diagram, %d nodes, %d edges, truncated %v)\n", out, format, len(data.Nodes), len(data.Edges), truncated)
			return nil
		}
		payload, err := json.Marshal(data)
		if err != nil {
			return err
		}
		if err := os.MkdirAll(filepath.Dir(output), 0700); err != nil {
			return err
		}
		html := strings.Replace(vizTemplate, "__DATA__", string(payload), 1)
		if err := writeFileAtomic(output, []byte(html), 0600); err != nil {
			return err
		}
		fmt.Fprintf(cmd.OutOrStdout(), "wrote %s (%d nodes, %d edges)\n", output, len(data.Nodes), len(data.Edges))
		return nil
	}}
	cmd.Flags().StringVarP(&output, "output", "o", "./graph.html", "output file")
	cmd.Flags().StringVar(&output, "out", "./graph.html", "output file (alias)")
	cmd.Flags().StringVar(&output, "file", "./graph.html", "output file (alias)")
	cmd.Flags().StringVar(&format, "format", "html", "output format: html, mermaid or dot")
	cmd.Flags().IntVar(&limit, "limit", 200, "maximum diagram nodes for mermaid and dot (1-1000)")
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
		unscoped := graph.UnscopedID(id)
		if !fileNodes[file] {
			data.Nodes = append(data.Nodes, vizNode{ID: "file:" + file, Label: file, Group: "file", File: file})
			fileNodes[file] = true
		}
		data.Nodes = append(data.Nodes, vizNode{ID: unscoped, Label: name, Group: "symbol", File: file, Kind: kind, Line: line, Signature: signature})
		nodeSet[unscoped] = true
		data.Edges = append(data.Edges, vizEdge{Source: "file:" + file, Target: unscoped, Kind: "contains"})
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
		fromUnscoped := graph.UnscopedID(fromID)
		toUnscoped := graph.UnscopedID(toID)
		if !nodeSet[fromUnscoped] || !nodeSet[toUnscoped] {
			data.UnresolvedCalls++
			continue
		}
		data.Edges = append(data.Edges, vizEdge{Source: fromUnscoped, Target: toUnscoped, Kind: "call", Resolution: resolution})
	}
	if err := relRows.Err(); err != nil {
		return data, err
	}
	return data, nil
}
