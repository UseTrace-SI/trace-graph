package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"html"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/spf13/cobra"
)

type reportCount struct {
	Name  string `json:"name"`
	Count int    `json:"count"`
}

type reportFileStat struct {
	File          string `json:"file"`
	Symbols       int    `json:"symbols"`
	InboundCalls  int    `json:"inbound_calls"`
	OutboundCalls int    `json:"outbound_calls"`
}

type reportSymbolStat struct {
	ID            string `json:"id"`
	Name          string `json:"name"`
	Kind          string `json:"kind"`
	File          string `json:"file"`
	Line          int    `json:"line"`
	InboundCalls  int    `json:"inbound_calls"`
	OutboundCalls int    `json:"outbound_calls"`
}

type reportCallEdge struct {
	FromSymbol string `json:"from_symbol"`
	FromFile   string `json:"from_file"`
	ToSymbol   string `json:"to_symbol"`
	ToFile     string `json:"to_file"`
	Resolution string `json:"resolution,omitempty"`
}

type graphReport struct {
	Protocol        int                `json:"protocol"`
	Repo            string             `json:"repo"`
	IndexedAt       int64              `json:"indexed_at"`
	Files           int                `json:"files"`
	Symbols         int                `json:"symbols"`
	CallEdges       int                `json:"call_edges"`
	UnresolvedCalls int                `json:"unresolved_calls"`
	Kinds           []reportCount      `json:"kinds"`
	TopFiles        []reportFileStat   `json:"top_files"`
	TopSymbols      []reportSymbolStat `json:"top_symbols"`
	Calls           []reportCallEdge   `json:"calls"`
}

func buildGraphReport(data vizData, top int) graphReport {
	if top <= 0 {
		top = 15
	}
	rep := graphReport{
		Protocol:        1,
		Repo:            data.Repo,
		IndexedAt:       data.IndexedAt,
		UnresolvedCalls: data.UnresolvedCalls,
		Kinds:           []reportCount{},
		TopFiles:        []reportFileStat{},
		TopSymbols:      []reportSymbolStat{},
		Calls:           []reportCallEdge{},
	}

	kindCounts := map[string]int{}
	fileStats := map[string]*reportFileStat{}
	symByID := map[string]*reportSymbolStat{}

	ensureFile := func(f string) *reportFileStat {
		st, ok := fileStats[f]
		if !ok {
			st = &reportFileStat{File: f}
			fileStats[f] = st
		}
		return st
	}

	for _, n := range data.Nodes {
		switch n.Group {
		case "file":
			rep.Files++
			ensureFile(n.File)
		case "symbol":
			rep.Symbols++
			k := n.Kind
			if k == "" {
				k = "symbol"
			}
			kindCounts[k]++
			ensureFile(n.File).Symbols++
			symByID[n.ID] = &reportSymbolStat{
				ID:   n.ID,
				Name: n.Label,
				Kind: k,
				File: n.File,
				Line: n.Line,
			}
		}
	}

	for _, e := range data.Edges {
		if e.Kind != "call" {
			continue
		}
		rep.CallEdges++
		src := symByID[e.Source]
		dst := symByID[e.Target]
		if src != nil {
			src.OutboundCalls++
			ensureFile(src.File).OutboundCalls++
		}
		if dst != nil {
			dst.InboundCalls++
			ensureFile(dst.File).InboundCalls++
		}
		if src != nil && dst != nil {
			rep.Calls = append(rep.Calls, reportCallEdge{
				FromSymbol: src.Name,
				FromFile:   src.File,
				ToSymbol:   dst.Name,
				ToFile:     dst.File,
				Resolution: e.Resolution,
			})
		}
	}

	for k, c := range kindCounts {
		rep.Kinds = append(rep.Kinds, reportCount{Name: k, Count: c})
	}
	sort.Slice(rep.Kinds, func(i, j int) bool {
		if rep.Kinds[i].Count != rep.Kinds[j].Count {
			return rep.Kinds[i].Count > rep.Kinds[j].Count
		}
		return rep.Kinds[i].Name < rep.Kinds[j].Name
	})

	allFiles := make([]reportFileStat, 0, len(fileStats))
	for _, f := range fileStats {
		allFiles = append(allFiles, *f)
	}
	sort.Slice(allFiles, func(i, j int) bool {
		ai := allFiles[i].Symbols + allFiles[i].InboundCalls + allFiles[i].OutboundCalls
		aj := allFiles[j].Symbols + allFiles[j].InboundCalls + allFiles[j].OutboundCalls
		if ai != aj {
			return ai > aj
		}
		return allFiles[i].File < allFiles[j].File
	})
	if len(allFiles) > top {
		allFiles = allFiles[:top]
	}
	rep.TopFiles = allFiles

	allSyms := make([]reportSymbolStat, 0, len(symByID))
	for _, s := range symByID {
		if s.InboundCalls > 0 || s.OutboundCalls > 0 {
			allSyms = append(allSyms, *s)
		}
	}
	sort.Slice(allSyms, func(i, j int) bool {
		if allSyms[i].InboundCalls != allSyms[j].InboundCalls {
			return allSyms[i].InboundCalls > allSyms[j].InboundCalls
		}
		if allSyms[i].OutboundCalls != allSyms[j].OutboundCalls {
			return allSyms[i].OutboundCalls > allSyms[j].OutboundCalls
		}
		if allSyms[i].File != allSyms[j].File {
			return allSyms[i].File < allSyms[j].File
		}
		return allSyms[i].Name < allSyms[j].Name
	})
	if len(allSyms) > top {
		allSyms = allSyms[:top]
	}
	rep.TopSymbols = allSyms

	sort.Slice(rep.Calls, func(i, j int) bool {
		if rep.Calls[i].FromFile != rep.Calls[j].FromFile {
			return rep.Calls[i].FromFile < rep.Calls[j].FromFile
		}
		if rep.Calls[i].FromSymbol != rep.Calls[j].FromSymbol {
			return rep.Calls[i].FromSymbol < rep.Calls[j].FromSymbol
		}
		return rep.Calls[i].ToSymbol < rep.Calls[j].ToSymbol
	})
	if len(rep.Calls) > 200 {
		rep.Calls = rep.Calls[:200]
	}
	return rep
}

func reportStamp(ms int64) string {
	if ms <= 0 {
		return "—"
	}
	return time.UnixMilli(ms).UTC().Format(time.RFC3339)
}

func renderReportMarkdown(r graphReport) string {
	cell := func(s string) string {
		s = strings.NewReplacer("\r", " ", "\n", " ", "`", "'", "|", `\|`).Replace(s)
		return strings.TrimSpace(s)
	}
	var b strings.Builder
	b.WriteString("# Trace Graph Architecture Report\n\n")
	fmt.Fprintf(&b, "- **Repository:** `%s`\n", cell(r.Repo))
	fmt.Fprintf(&b, "- **Indexed at:** %s\n", reportStamp(r.IndexedAt))
	fmt.Fprintf(&b, "- **Files:** %d · **Symbols:** %d · **Resolved calls:** %d · **Unresolved calls:** %d\n\n", r.Files, r.Symbols, r.CallEdges, r.UnresolvedCalls)

	b.WriteString("## Symbol Breakdown\n\n")
	if len(r.Kinds) == 0 {
		b.WriteString("_(no symbols indexed)_\n\n")
	} else {
		b.WriteString("| Kind | Count |\n| --- | ---: |\n")
		for _, k := range r.Kinds {
			fmt.Fprintf(&b, "| `%s` | %d |\n", cell(k.Name), k.Count)
		}
		b.WriteString("\n")
	}

	b.WriteString("## Hotspot Files\n\n")
	if len(r.TopFiles) == 0 {
		b.WriteString("_(no files indexed)_\n\n")
	} else {
		b.WriteString("| File | Symbols | Inbound Calls | Outbound Calls |\n| --- | ---: | ---: | ---: |\n")
		for _, f := range r.TopFiles {
			fmt.Fprintf(&b, "| `%s` | %d | %d | %d |\n", cell(f.File), f.Symbols, f.InboundCalls, f.OutboundCalls)
		}
		b.WriteString("\n")
	}

	b.WriteString("## Most-Connected Symbols\n\n")
	if len(r.TopSymbols) == 0 {
		b.WriteString("_(no resolved call relationships)_\n\n")
	} else {
		b.WriteString("| Symbol | Kind | Location | Inbound | Outbound |\n| --- | --- | --- | ---: | ---: |\n")
		for _, s := range r.TopSymbols {
			fmt.Fprintf(&b, "| `%s` | %s | `%s:%d` | %d | %d |\n",
				cell(s.Name),
				cell(s.Kind),
				cell(s.File),
				s.Line,
				s.InboundCalls,
				s.OutboundCalls,
			)
		}
		b.WriteString("\n")
	}

	if len(r.Calls) > 0 {
		b.WriteString("## Call Edges\n\n")
		b.WriteString("| Caller | Callee | Resolution |\n| --- | --- | --- |\n")
		for _, c := range r.Calls {
			fmt.Fprintf(&b, "| `%s` (`%s`) | `%s` (`%s`) | %s |\n",
				cell(c.FromSymbol),
				cell(c.FromFile),
				cell(c.ToSymbol),
				cell(c.ToFile),
				cell(c.Resolution),
			)
		}
		b.WriteString("\n")
	}
	return b.String()
}

func renderReportHTML(r graphReport) string {
	esc := html.EscapeString
	var b strings.Builder
	b.WriteString(`<!DOCTYPE html>
<html lang="en">
<head>
<meta charset="utf-8">
<meta name="viewport" content="width=device-width, initial-scale=1">
<meta http-equiv="Content-Security-Policy" content="default-src 'none'; style-src 'unsafe-inline'; script-src 'unsafe-inline'; img-src data:;">
<title>Trace Graph Report — `)
	b.WriteString(esc(filepath.Base(r.Repo)))
	b.WriteString(`</title>
<style>
  :root { --bg:#faf9f6; --surface:#ffffff; --border:#e6e2d8; --text:#18181b; --muted:#57534e; --accent:#2563eb; --chip:#f1efe9; }
  @media (prefers-color-scheme: dark) {
    :root { --bg:#0f1115; --surface:#161920; --border:#272b36; --text:#f3f4f6; --muted:#9ca3af; --accent:#60a5fa; --chip:#1f2430; }
  }
  * { box-sizing: border-box; }
  body { margin: 0; font: 14px/1.55 system-ui, -apple-system, sans-serif; background: var(--bg); color: var(--text); }
  main { max-width: 1080px; margin: 0 auto; padding: 32px 20px 64px; }
  header { display: flex; flex-wrap: wrap; justify-content: space-between; align-items: flex-end; gap: 16px; border-bottom: 1px solid var(--border); padding-bottom: 20px; margin-bottom: 24px; }
  h1 { margin: 0 0 6px; font-size: 24px; letter-spacing: -0.02em; }
  .meta { color: var(--muted); font-size: 13px; }
  .search { padding: 8px 12px; border-radius: 8px; border: 1px solid var(--border); background: var(--surface); color: var(--text); min-width: 240px; }
  .cards { display: grid; grid-template-columns: repeat(auto-fit, minmax(160px, 1fr)); gap: 12px; margin-bottom: 28px; }
  .card { background: var(--surface); border: 1px solid var(--border); border-radius: 10px; padding: 14px 16px; }
  .card .label { color: var(--muted); font-size: 12px; text-transform: uppercase; letter-spacing: 0.05em; }
  .card .value { font-size: 26px; font-weight: 700; margin-top: 4px; }
  h2 { font-size: 16px; margin: 28px 0 10px; }
  .panel { background: var(--surface); border: 1px solid var(--border); border-radius: 10px; overflow-x: auto; }
  table { width: 100%; border-collapse: collapse; font-size: 13px; }
  th, td { text-align: left; padding: 9px 12px; border-bottom: 1px solid var(--border); }
  th { font-weight: 600; color: var(--muted); font-size: 12px; text-transform: uppercase; letter-spacing: 0.04em; }
  tr:last-child td { border-bottom: none; }
  td.num, th.num { text-align: right; font-variant-numeric: tabular-nums; }
  code { font-family: ui-monospace, SFMono-Regular, Menlo, monospace; font-size: 12.5px; background: var(--chip); padding: 2px 5px; border-radius: 4px; }
  .bar-track { display: inline-block; width: 120px; height: 7px; border-radius: 999px; background: var(--chip); vertical-align: middle; overflow: hidden; margin-right: 8px; }
  .bar-fill { display: block; height: 100%; background: var(--accent); border-radius: 999px; }
  .empty { color: var(--muted); padding: 16px; font-style: italic; }
  .hidden { display: none; }
  @media print { .search { display: none; } body { background: #fff; color: #000; } .card, .panel { break-inside: avoid; } }
</style>
</head>
<body>
<main>
<header>
  <div>
    <h1>Trace Graph Architecture Report</h1>
    <div class="meta">Repository: <code>`)
	b.WriteString(esc(r.Repo))
	b.WriteString(`</code> · Indexed: `)
	b.WriteString(esc(reportStamp(r.IndexedAt)))
	b.WriteString(`</div>
  </div>
  <input id="filter" class="search" type="search" placeholder="Filter files, symbols, edges..." aria-label="Filter report">
</header>
<section class="cards">
  <div class="card"><div class="label">Files</div><div class="value">`)
	fmt.Fprintf(&b, "%d", r.Files)
	b.WriteString(`</div></div>
  <div class="card"><div class="label">Symbols</div><div class="value">`)
	fmt.Fprintf(&b, "%d", r.Symbols)
	b.WriteString(`</div></div>
  <div class="card"><div class="label">Resolved Calls</div><div class="value">`)
	fmt.Fprintf(&b, "%d", r.CallEdges)
	b.WriteString(`</div></div>
  <div class="card"><div class="label">Unresolved Calls</div><div class="value">`)
	fmt.Fprintf(&b, "%d", r.UnresolvedCalls)
	b.WriteString(`</div></div>
  <div class="card"><div class="label">Symbol Kinds</div><div class="value">`)
	fmt.Fprintf(&b, "%d", len(r.Kinds))
	b.WriteString(`</div></div>
</section>
`)

	// Symbol kinds
	b.WriteString(`<h2>Symbol Breakdown</h2><div class="panel">`)
	if len(r.Kinds) == 0 {
		b.WriteString(`<div class="empty">No symbols indexed.</div>`)
	} else {
		maxKind := r.Kinds[0].Count
		if maxKind <= 0 {
			maxKind = 1
		}
		b.WriteString(`<table><thead><tr><th>Kind</th><th>Share</th><th class="num">Count</th></tr></thead><tbody>`)
		for _, k := range r.Kinds {
			pct := k.Count * 100 / maxKind
			if pct < 4 && k.Count > 0 {
				pct = 4
			}
			fmt.Fprintf(&b, `<tr data-row><td><code>%s</code></td><td><span class="bar-track"><span class="bar-fill" style="width:%d%%"></span></span></td><td class="num">%d</td></tr>`, esc(k.Name), pct, k.Count)
		}
		b.WriteString(`</tbody></table>`)
	}
	b.WriteString(`</div>`)

	// Top files
	b.WriteString(`<h2>Hotspot Files</h2><div class="panel">`)
	if len(r.TopFiles) == 0 {
		b.WriteString(`<div class="empty">No files indexed.</div>`)
	} else {
		b.WriteString(`<table><thead><tr><th>File</th><th class="num">Symbols</th><th class="num">Inbound Calls</th><th class="num">Outbound Calls</th></tr></thead><tbody>`)
		for _, f := range r.TopFiles {
			fmt.Fprintf(&b, `<tr data-row><td><code>%s</code></td><td class="num">%d</td><td class="num">%d</td><td class="num">%d</td></tr>`,
				esc(f.File), f.Symbols, f.InboundCalls, f.OutboundCalls)
		}
		b.WriteString(`</tbody></table>`)
	}
	b.WriteString(`</div>`)

	// Top symbols
	b.WriteString(`<h2>Most-Connected Symbols</h2><div class="panel">`)
	if len(r.TopSymbols) == 0 {
		fmt.Fprintf(&b, `<div class="empty">No resolved call relationships. Unresolved calls: %d.</div>`, r.UnresolvedCalls)
	} else {
		b.WriteString(`<table><thead><tr><th>Symbol</th><th>Kind</th><th>Location</th><th class="num">Inbound</th><th class="num">Outbound</th></tr></thead><tbody>`)
		for _, s := range r.TopSymbols {
			fmt.Fprintf(&b, `<tr data-row><td><code>%s</code></td><td>%s</td><td><code>%s:%d</code></td><td class="num">%d</td><td class="num">%d</td></tr>`,
				esc(s.Name), esc(s.Kind), esc(s.File), s.Line, s.InboundCalls, s.OutboundCalls)
		}
		b.WriteString(`</tbody></table>`)
	}
	b.WriteString(`</div>`)

	// Call edges
	if len(r.Calls) > 0 {
		b.WriteString(`<h2>Call Edges</h2><div class="panel"><table><thead><tr><th>Caller</th><th>Callee</th><th>Resolution</th></tr></thead><tbody>`)
		for _, c := range r.Calls {
			fmt.Fprintf(&b, `<tr data-row><td><code>%s</code> <span class="meta">(%s)</span></td><td><code>%s</code> <span class="meta">(%s)</span></td><td>%s</td></tr>`,
				esc(c.FromSymbol), esc(c.FromFile), esc(c.ToSymbol), esc(c.ToFile), esc(c.Resolution))
		}
		b.WriteString(`</tbody></table></div>`)
	}

	b.WriteString(`
</main>
<script>
(function () {
  var input = document.getElementById("filter");
  if (!input) return;
  input.addEventListener("input", function () {
    var q = input.value.trim().toLowerCase();
    var rows = document.querySelectorAll("tr[data-row]");
    for (var i = 0; i < rows.length; i++) {
      var text = (rows[i].textContent || "").toLowerCase();
      rows[i].classList.toggle("hidden", q !== "" && text.indexOf(q) === -1);
    }
  });
})();
</script>
</body>
</html>
`)
	return b.String()
}

func reportCmd() *cobra.Command {
	var format, out string
	var top int
	var asJSON bool
	cmd := &cobra.Command{
		Use:   "report",
		Short: "Generate a self-contained HTML or Markdown architecture report",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			format = strings.ToLower(strings.TrimSpace(format))
			if format != "md" && format != "markdown" && format != "html" {
				return fmt.Errorf("unsupported report format %q (want md or html)", format)
			}
			if format == "markdown" {
				format = "md"
			}
			if top < 1 || top > 500 {
				return fmt.Errorf("top must be between 1 and 500")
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
			rep := buildGraphReport(data, top)
			var rendered string
			if format == "html" {
				rendered = renderReportHTML(rep)
				if out == "" {
					out = "./graph-report.html"
				}
			} else {
				rendered = renderReportMarkdown(rep)
			}
			if out == "" || out == "-" {
				if asJSON {
					return json.NewEncoder(cmd.OutOrStdout()).Encode(rep)
				}
				_, err = io.WriteString(cmd.OutOrStdout(), rendered)
				return err
			}
			if err := os.MkdirAll(filepath.Dir(out), 0700); err != nil {
				return err
			}
			if err := writeFileAtomic(out, []byte(rendered), 0600); err != nil {
				return err
			}
			if asJSON {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(map[string]any{
					"format": format,
					"path":   out,
					"report": rep,
				})
			}
			_, err = fmt.Fprintf(cmd.OutOrStdout(), "wrote %s (%s report: %d files, %d symbols, %d call edges)\n", out, format, rep.Files, rep.Symbols, rep.CallEdges)
			return err
		},
	}
	cmd.Flags().StringVar(&format, "format", "md", "report format: md or html")
	cmd.Flags().StringVarP(&out, "out", "o", "", "output file path (md: stdout when omitted or -; html: ./graph-report.html by default, - for stdout)")
	cmd.Flags().IntVar(&top, "top", 15, "maximum hotspot files and symbols to list (1-500)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit JSON report summary")
	return cmd
}
