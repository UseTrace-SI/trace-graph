package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/UseTrace-SI/trace-graph/internal/graph"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func connectMCP(t *testing.T, repo, db string) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	server, err := newMCPServer(repo, db).Connect(ctx, serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { server.Close() })
	client, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(ctx, clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })
	return client
}

// callMCP calls a tool and decodes its structured result into out. It
// returns the tool error text, or "" on success.
func callMCP(t *testing.T, client *mcp.ClientSession, name string, args map[string]any, out any) string {
	t.Helper()
	result, err := client.CallTool(context.Background(), &mcp.CallToolParams{Name: name, Arguments: args})
	if err != nil {
		t.Fatalf("%s: %v", name, err)
	}
	if result.IsError {
		var text []string
		for _, content := range result.Content {
			if c, ok := content.(*mcp.TextContent); ok {
				text = append(text, c.Text)
			}
		}
		return strings.Join(text, " ")
	}
	encoded, err := json.Marshal(result.StructuredContent)
	if err != nil {
		t.Fatal(err)
	}
	if len(encoded) > maxMCPBytes {
		t.Fatalf("%s returned %d bytes", name, len(encoded))
	}
	if err := json.Unmarshal(encoded, out); err != nil {
		t.Fatalf("%s: %v: %s", name, err, encoded)
	}
	return ""
}

func TestMCPToolsAreReadOnlyAndAnswerFromTheIndex(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "graph.db")
	compareTestGit(t, root, "init", "-q")
	write := func(name, text string) {
		t.Helper()
		if err := os.WriteFile(filepath.Join(root, name), []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
	}
	for i := 0; i < 2; i++ {
		write("a.go", fmt.Sprintf("package p\n\n// revision %d\nfunc AnalyzeRepo() { analyzeFile() }\n", i))
		write("b.go", fmt.Sprintf("package p\n\n// revision %d\nfunc analyzeFile() {}\nfunc Caller() { AnalyzeRepo() }\nfunc orphan() {}\n", i))
		compareTestGit(t, root, "add", "-A")
		compareTestGit(t, root, "commit", "-qm", fmt.Sprintf("change %d", i))
	}
	client := connectMCP(t, root, path)

	tools, err := client.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, tool := range tools.Tools {
		names = append(names, tool.Name)
		if tool.InputSchema == nil {
			t.Fatalf("%s has no input schema", tool.Name)
		}
		if tool.Name == "graph_refresh" {
			// The only writer: it updates the index and nothing else.
			if tool.Annotations == nil || tool.Annotations.ReadOnlyHint || tool.Annotations.DestructiveHint == nil || *tool.Annotations.DestructiveHint || !tool.Annotations.IdempotentHint {
				t.Fatalf("graph_refresh annotations: %+v", tool.Annotations)
			}
			continue
		}
		if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint || tool.Description == "" {
			t.Fatalf("%s is not described as read-only: %+v", tool.Name, tool.Annotations)
		}
	}
	sort.Strings(names)
	if got := strings.Join(names, ","); got != "graph_boundaries,graph_cochange,graph_complexity,graph_context,graph_dead_code,graph_def,graph_diagram,graph_impact,graph_map,graph_neighbors,graph_query,graph_refresh,graph_search" {
		t.Fatalf("tools: %s", got)
	}

	// Before an index exists, index tools fail without creating one.
	var symbols mcpSymbolsOutput
	if msg := callMCP(t, client, "graph_search", map[string]any{"query": "analyze"}, &symbols); !strings.Contains(msg, "run trace-graph refresh") {
		t.Fatalf("missing index: %q", msg)
	}
	if _, err := os.Stat(path); !os.IsNotExist(err) {
		t.Fatalf("a tool created the index: %v", err)
	}
	var missing codeContext
	if msg := callMCP(t, client, "graph_context", map[string]any{"query": "analyze"}, &missing); msg != "" || missing.Status != "missing_index" {
		t.Fatalf("context without index: %q %+v", msg, missing)
	}

	runContextCLI(t, root, path, "refresh")

	if msg := callMCP(t, client, "graph_search", map[string]any{"query": "analyze", "limit": 1}, &symbols); msg != "" {
		t.Fatal(msg)
	}
	if len(symbols.Symbols) != 1 || !symbols.Truncated || symbols.Repo != root {
		t.Fatalf("search limit: %+v", symbols)
	}
	if msg := callMCP(t, client, "graph_search", map[string]any{"query": "analyze"}, &symbols); msg != "" || len(symbols.Symbols) != 2 || symbols.Truncated {
		t.Fatalf("search: %q %+v", msg, symbols)
	}
	if msg := callMCP(t, client, "graph_search", map[string]any{"query": "analyze", "limit": 51}, &symbols); !strings.Contains(msg, "limit must be 1-50") {
		t.Fatalf("unbounded limit accepted: %q", msg)
	}

	if msg := callMCP(t, client, "graph_def", map[string]any{"name": "analyzeFile"}, &symbols); msg != "" || len(symbols.Symbols) != 1 || symbols.Symbols[0].File != "b.go" || symbols.Symbols[0].Line != 4 {
		t.Fatalf("def: %q %+v", msg, symbols)
	}

	// Tree-sitter builds observe calls but leave their targets unresolved.
	resolved := !strings.HasPrefix(graph.Capabilities().Analyzer, "treesitter")
	var neighbors mcpNeighborsOutput
	if msg := callMCP(t, client, "graph_neighbors", map[string]any{"symbol": "AnalyzeRepo"}, &neighbors); msg != "" || len(neighbors.Definitions) != 1 {
		t.Fatalf("neighbors: %q %+v", msg, neighbors)
	}
	if resolved && (len(neighbors.Callers) != 1 || neighbors.Callers[0].Symbol != "Caller") {
		t.Fatalf("neighbors callers: %+v", neighbors)
	}

	var impact impactReport
	if msg := callMCP(t, client, "graph_impact", map[string]any{"symbol": "analyzeFile"}, &impact); msg != "" {
		t.Fatal(msg)
	}
	var chain []string
	for _, node := range impact.Nodes {
		chain = append(chain, fmt.Sprintf("%s@%d", node.Name, node.Distance))
	}
	want := "AnalyzeRepo@1,Caller@2"
	if !resolved {
		want = ""
	}
	if impact.Direction != "callers" || impact.Depth != 3 || strings.Join(chain, ",") != want {
		t.Fatalf("impact: %+v %v", impact, chain)
	}
	if msg := callMCP(t, client, "graph_impact", map[string]any{"symbol": "analyzeFile", "direction": "sideways"}, &impact); !strings.Contains(msg, "direction must be") {
		t.Fatalf("invalid direction: %q", msg)
	}

	var code codeContext
	if msg := callMCP(t, client, "graph_context", map[string]any{"query": "caller", "limit": 5}, &code); msg != "" || code.Status != "ready" || len(code.Symbols) != 1 || code.Symbols[0].Name != "Caller" || len(code.Relations) == 0 {
		t.Fatalf("context: %q %+v", msg, code)
	}
	if msg := callMCP(t, client, "graph_context", map[string]any{"path": "../outside.go"}, &code); !strings.Contains(msg, "relative to the repository") {
		t.Fatalf("escaping path accepted: %q", msg)
	}

	var cochange mcpCochangeOutput
	if msg := callMCP(t, client, "graph_cochange", map[string]any{"max_count": 10}, &cochange); msg != "" || len(cochange.Pairs) != 1 || cochange.Pairs[0].A != "a.go" || cochange.Pairs[0].B != "b.go" || cochange.Pairs[0].Count != 2 {
		t.Fatalf("cochange: %q %+v", msg, cochange)
	}

	var dead mcpDeadCodeOutput
	// Tree-sitter builds resolve no call targets, so every candidate is
	// low confidence and omitted by default.
	treesitter := strings.HasPrefix(graph.Capabilities().Analyzer, "treesitter")
	wantConfidence, wantDefault := "high", 1
	if treesitter {
		wantConfidence, wantDefault = "low", 0
	}
	if msg := callMCP(t, client, "graph_dead_code", map[string]any{"include_low_confidence": true}, &dead); msg != "" {
		t.Fatalf("dead code: %q %+v", msg, dead)
	}
	foundOrphan := false
	for _, symbol := range dead.Symbols {
		if symbol.Name == "orphan" {
			foundOrphan = true
			if symbol.Confidence != wantConfidence {
				t.Fatalf("orphan confidence: %+v", symbol)
			}
		}
	}
	if !foundOrphan || (!treesitter && len(dead.Symbols) != 1) {
		t.Fatalf("dead code: %+v", dead)
	}
	if msg := callMCP(t, client, "graph_dead_code", map[string]any{}, &dead); msg != "" || len(dead.Symbols) != wantDefault || (treesitter && dead.LowConfidenceOmitted == 0) {
		t.Fatalf("dead code default confidence: %q %+v", msg, dead)
	}
	if msg := callMCP(t, client, "graph_dead_code", map[string]any{"include_low_confidence": true, "exclude": []string{"a.go"}}, &dead); msg != "" {
		t.Fatalf("dead code exclude other file: %q %+v", msg, dead)
	}
	for _, symbol := range dead.Symbols {
		if symbol.File == "a.go" {
			t.Fatalf("excluded file listed: %+v", dead)
		}
	}
	if msg := callMCP(t, client, "graph_dead_code", map[string]any{"include_low_confidence": true, "exclude": []string{"*.go"}}, &dead); msg != "" || len(dead.Symbols) != 0 {
		t.Fatalf("dead code exclude all: %q %+v", msg, dead)
	}

	var bounds mcpBoundariesOutput
	if msg := callMCP(t, client, "graph_boundaries", map[string]any{}, &bounds); msg != "" || len(bounds.Boundaries) == 0 || len(bounds.CrossBoundaryCalls) != 0 {
		t.Fatalf("boundaries: %q %+v", msg, bounds)
	}

	wantScore := 2
	if treesitter {
		wantScore = 1 // no call targets are resolved
	}
	var cplx mcpComplexityOutput
	if msg := callMCP(t, client, "graph_complexity", map[string]any{"limit": 2}, &cplx); msg != "" || len(cplx.Symbols) != 2 || !cplx.Truncated || cplx.Symbols[0].Score != wantScore {
		t.Fatalf("complexity: %q %+v", msg, cplx)
	}
	if msg := callMCP(t, client, "graph_complexity", map[string]any{"limit": 201}, &cplx); !strings.Contains(msg, "limit must be 1-200") {
		t.Fatalf("complexity limit: %q", msg)
	}

	var diagram mcpDiagramOutput
	if msg := callMCP(t, client, "graph_diagram", map[string]any{"format": "mermaid", "limit": 3}, &diagram); msg != "" || !strings.HasPrefix(diagram.Diagram, "graph LR") || !diagram.Truncated {
		t.Fatalf("diagram: %q %+v", msg, diagram)
	}
	if msg := callMCP(t, client, "graph_diagram", map[string]any{"format": "dot"}, &diagram); msg != "" || !strings.HasPrefix(diagram.Diagram, "digraph trace_graph") {
		t.Fatalf("dot diagram: %q %+v", msg, diagram)
	}
	if msg := callMCP(t, client, "graph_diagram", map[string]any{"format": "svg"}, &diagram); !strings.Contains(msg, "format must be mermaid or dot") {
		t.Fatalf("diagram format: %q", msg)
	}

	var filtered mcpSymbolsOutput
	if msg := callMCP(t, client, "graph_query", map[string]any{"where": []string{"kind=func"}}, &filtered); msg != "" || len(filtered.Symbols) != 4 {
		t.Fatalf("query where kind: %q %+v", msg, filtered)
	}
	if msg := callMCP(t, client, "graph_query", map[string]any{"query": "analyze", "where": []string{"file=a.go"}}, &filtered); msg != "" || len(filtered.Symbols) != 1 || filtered.Symbols[0].Name != "AnalyzeRepo" {
		t.Fatalf("query words and where: %q %+v", msg, filtered)
	}
	if msg := callMCP(t, client, "graph_query", map[string]any{"where": []string{"table=secrets"}}, &filtered); !strings.Contains(msg, "unknown where field") {
		t.Fatalf("query unknown field: %q", msg)
	}
	if msg := callMCP(t, client, "graph_query", map[string]any{"where": []string{"kind"}}, &filtered); !strings.Contains(msg, "no operator") {
		t.Fatalf("query missing operator: %q", msg)
	}
	if msg := callMCP(t, client, "graph_query", map[string]any{}, &filtered); !strings.Contains(msg, "needs words or where") {
		t.Fatalf("query empty: %q", msg)
	}

	var repoMapOut repoMap
	if msg := callMCP(t, client, "graph_map", map[string]any{"tokens": 200}, &repoMapOut); msg != "" || repoMapOut.Text == "" || repoMapOut.UsedTokens > 200 || repoMapOut.Tokens != 200 {
		t.Fatalf("map: %q %+v", msg, repoMapOut)
	}
	if msg := callMCP(t, client, "graph_map", map[string]any{"tokens": 4001}, &repoMapOut); !strings.Contains(msg, "tokens must be 1-4000") {
		t.Fatalf("map tokens: %q", msg)
	}
}

// Every list result is shortened to fit maxMCPBytes, and marked truncated.
func TestMCPResultsAreBoundedInBytes(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(t.TempDir(), "graph.db")
	var src strings.Builder
	src.WriteString("package p\n")
	// Long names make every build's symbols large (Tree-sitter signatures
	// hold only the node kind and name).
	for i := 0; i < 40; i++ {
		fmt.Fprintf(&src, "func Wide%02d%s() {}\n", i, strings.Repeat("x", 1500))
	}
	if err := os.WriteFile(filepath.Join(root, "wide.go"), []byte(src.String()), 0600); err != nil {
		t.Fatal(err)
	}
	runContextCLI(t, root, path, "refresh")
	client := connectMCP(t, root, path)
	var symbols mcpSymbolsOutput
	if msg := callMCP(t, client, "graph_search", map[string]any{"query": "wide", "limit": 50}, &symbols); msg != "" {
		t.Fatal(msg)
	}
	if !symbols.Truncated || len(symbols.Symbols) == 0 || len(symbols.Symbols) >= 40 {
		t.Fatalf("large search result not bounded: %d symbols, truncated %v", len(symbols.Symbols), symbols.Truncated)
	}
	var code codeContext
	if msg := callMCP(t, client, "graph_context", map[string]any{"query": "wide", "limit": 50}, &code); msg != "" || !code.Truncated {
		t.Fatalf("large context result not bounded: %q %d", msg, len(code.Symbols))
	}
}

func TestMCPInstructionsAndConcurrentAutoRefresh(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dbFile := filepath.Join(t.TempDir(), "graph.db")
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package p\nfunc Alpha() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	client := connectMCP(t, root, dbFile)
	if instr := client.InitializeResult().Instructions; !strings.Contains(instr, "trace-graph") || !strings.Contains(instr, "graph_refresh") {
		t.Fatalf("MCP ServerOptions.Instructions missing guidance: %q", instr)
	}

	// Concurrent prepare calls with --auto-refresh use double-checked locking
	// so every caller sees a fresh index after the single refresh completes.
	srv := &mcpServer{repo: root, db: dbFile, options: mcpOptions{autoRefresh: true}}
	start := make(chan struct{})
	const callers = 6
	results := make([]*graph.Freshness, callers)
	var wg sync.WaitGroup
	for i := 0; i < callers; i++ {
		wg.Add(1)
		go func(idx int) {
			defer wg.Done()
			<-start
			results[idx] = srv.prepare(context.Background())
		}(i)
	}
	close(start)
	wg.Wait()
	for i, f := range results {
		if f == nil || f.State != graph.FreshnessFresh {
			t.Fatalf("caller %d got freshness %+v, want fresh", i, f)
		}
	}
}
