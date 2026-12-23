package cli

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/UseTrace-SI/trace-graph/internal/graph"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func connectMCP(t *testing.T, repo, db string) *mcp.ClientSession {
	t.Helper()
	ctx := context.Background()
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	srv := newMCPServer(repo, db)
	t.Cleanup(func() { srv.Close() })
	server, err := srv.Connect(ctx, serverTransport, nil)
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
	if got := strings.Join(names, ","); got != "graph_boundaries,graph_cochange,graph_complexity,graph_context,graph_dead_code,graph_def,graph_diagram,graph_impact,graph_map,graph_neighbors,graph_query,graph_refresh,graph_search,graph_tests" {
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
	defer srv.Close()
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

func TestMCPSharedReadDBPoolConcurrentAndReopenAfterReplacement(t *testing.T) {
	noFreshnessCache(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dbFile := filepath.Join(t.TempDir(), "graph.db")
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package p\nfunc Original() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runContextCLI(t, root, dbFile, "refresh")

	srv := newMCPServer(root, dbFile)
	defer srv.Close()
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	session, err := srv.Connect(context.Background(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	client, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(context.Background(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer client.Close()

	// Concurrent reads share the pooled read-only *sql.DB without races.
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var out mcpSymbolsOutput
			if msg := callMCP(t, client, "graph_search", map[string]any{"query": "Original"}, &out); msg != "" || len(out.Symbols) != 1 {
				t.Errorf("concurrent search: %q %+v", msg, out)
			}
		}()
	}
	wg.Wait()
	srv.readMu.Lock()
	firstHandle := srv.readHandle
	srv.readMu.Unlock()
	if firstHandle == nil {
		t.Fatal("expected pooled readHandle to be cached")
	}

	// Replacing the DB file on disk must cause the server to reopen cleanly.
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package p\nfunc ReplacedDB() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	altDB := filepath.Join(t.TempDir(), "replacement.db")
	runContextCLI(t, root, altDB, "refresh")
	if runtime.GOOS == "windows" {
		// Windows refuses unlinking a file with open SQLite handles; reset the
		// pooled handle first so Windows CI still exercises pool retirement,
		// file replacement, and clean reopen.
		srv.resetReadDB()
	}
	if err := os.Remove(dbFile); err != nil {
		t.Fatal(err)
	}
	_ = os.Remove(dbFile + "-wal")
	_ = os.Remove(dbFile + "-shm")
	if err := os.Rename(altDB, dbFile); err != nil {
		t.Fatal(err)
	}

	var out mcpSymbolsOutput
	if msg := callMCP(t, client, "graph_search", map[string]any{"query": "ReplacedDB"}, &out); msg != "" || len(out.Symbols) != 1 || out.Symbols[0].Name != "ReplacedDB" {
		t.Fatalf("search after external DB replacement failed: %q %+v", msg, out)
	}
	srv.readMu.Lock()
	secondHandle := srv.readHandle
	srv.readMu.Unlock()
	if secondHandle == nil || secondHandle == firstHandle {
		t.Fatalf("expected new pooled readHandle after replacement")
	}

	// Refresh concurrently with reads must stay race-free and serve updated symbols.
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package p\nfunc AfterRefresh() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	var refreshed mcpRefreshOutput
	if msg := callMCP(t, client, "graph_refresh", map[string]any{"max_seconds": 30}, &refreshed); msg != "" || refreshed.Status != "ready" {
		t.Fatalf("graph_refresh failed: %q %+v", msg, refreshed)
	}
	if msg := callMCP(t, client, "graph_search", map[string]any{"query": "AfterRefresh"}, &out); msg != "" || len(out.Symbols) != 1 {
		t.Fatalf("search after graph_refresh failed: %q %+v", msg, out)
	}
}

func TestMCPContextValidatesBeforeAutoRefreshAndDeadCodeRejectsBadGlob(t *testing.T) {
	noFreshnessCache(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dbFile := filepath.Join(t.TempDir(), "graph.db")
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package p\nfunc Alpha() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}

	srv := newMCPServerOptions(root, dbFile, mcpOptions{autoRefresh: true})
	t.Cleanup(func() { srv.Close() })
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	session, err := srv.Connect(context.Background(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { session.Close() })
	client, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(context.Background(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })

	// Invalid path/query/exclude must fail BEFORE auto-refresh creates the index.
	var code codeContext
	for _, args := range []map[string]any{
		{"path": "../escape.go"},
		{"path": "C:relative.go"},
		{"path": "/abs/file.go"},
		{"query": strings.Repeat("q", 4097)},
	} {
		if msg := callMCP(t, client, "graph_context", args, &code); msg == "" {
			t.Fatalf("graph_context accepted invalid args %v", args)
		}
	}
	var dead mcpDeadCodeOutput
	if msg := callMCP(t, client, "graph_dead_code", map[string]any{"exclude": []string{"["}}, &dead); !strings.Contains(msg, "invalid exclude pattern") {
		t.Fatalf("graph_dead_code accepted invalid glob: %q", msg)
	}
	if _, err := os.Stat(dbFile); !os.IsNotExist(err) {
		t.Fatalf("invalid MCP arguments triggered auto-refresh and created %s", dbFile)
	}
}

func TestFitMCPBinarySearchAndEscapedDiagramAndMapBounds(t *testing.T) {
	// 1. Binary search in fitMCPCount stays O(log N) on large slices.
	items := make([]string, 500)
	for i := range items {
		items[i] = strings.Repeat("x", 400)
	}
	type payload struct {
		Items     []string `json:"items"`
		Truncated bool     `json:"truncated"`
	}
	p := payload{Items: items}
	steps := 0
	ok, err := fitMCPCount(&p, len(items), func(n int) {
		steps++
		p.Items = items[:n]
	}, func() {
		p.Truncated = true
	})
	if err != nil || !ok || !p.Truncated || len(p.Items) == 0 || len(p.Items) >= len(items) {
		t.Fatalf("fitMCPCount: ok=%v err=%v truncated=%v len=%d", ok, err, p.Truncated, len(p.Items))
	}
	if steps > 15 {
		t.Fatalf("fitMCPCount took %d steps for 500 items (expected O(log N) <= 15)", steps)
	}
	enc, _ := json.Marshal(p)
	if len(enc) > maxMCPBytes {
		t.Fatalf("fitted payload exceeds maxMCPBytes: %d", len(enc))
	}

	// 2. mcpRefreshOutput sets Truncated when FileWarnings overflow maxMCPBytes.
	var warnings []graph.FileWarning
	for i := 0; i < 400; i++ {
		warnings = append(warnings, graph.FileWarning{
			Path:    fmt.Sprintf("dir/file_%03d.go", i),
			Warning: strings.Repeat("collision ", 30),
		})
	}
	ref := mcpRefreshOutput{Repo: "/repo", Status: "ready", FileWarnings: warnings}
	if _, err := fitMCPSlice(&ref, &ref.FileWarnings, &ref.Truncated); err != nil {
		t.Fatal(err)
	}
	if !ref.Truncated || len(ref.FileWarnings) >= len(warnings) {
		t.Fatalf("mcpRefreshOutput did not mark truncated: %+v", ref.Truncated)
	}
	if enc, _ := json.Marshal(ref); len(enc) > maxMCPBytes {
		t.Fatalf("mcpRefreshOutput exceeds maxMCPBytes: %d", len(enc))
	}

	// 3. graph_diagram trims output when JSON escaping (<, >, &) pushes bytes over maxMCPBytes.
	for _, format := range []string{"mermaid", "dot"} {
		var b strings.Builder
		if format == "mermaid" {
			b.WriteString("graph LR\n")
		} else {
			b.WriteString("digraph trace_graph {\n  rankdir=LR;\n")
		}
		// '<' expands 6x to "\u003c" in encoding/json, so 20 KiB raw becomes >120 KiB JSON.
		escapedLabel := strings.Repeat("<", 100)
		for i := 0; i < 180; i++ {
			if format == "mermaid" {
				fmt.Fprintf(&b, "  n%d[\"%s\"]\n", i, escapedLabel)
			} else {
				fmt.Fprintf(&b, "  n%d [label=\"%s\", shape=box];\n", i, escapedLabel)
			}
		}
		if format == "dot" {
			b.WriteString("}\n")
		}
		out := mcpDiagramOutput{Repo: "/repo", Format: format, Diagram: b.String()}
		if err := fitMCPDiagram(&out); err != nil {
			t.Fatalf("%s fitMCPDiagram: %v", format, err)
		}
		if !out.Truncated || out.Diagram == "" {
			t.Fatalf("%s diagram not trimmed cleanly: truncated=%v len=%d", format, out.Truncated, len(out.Diagram))
		}
		if format == "dot" && !strings.HasSuffix(out.Diagram, "}\n") {
			t.Fatalf("dot diagram lost closing brace: %q", out.Diagram[max(0, len(out.Diagram)-30):])
		}
		if enc, _ := json.Marshal(out); len(enc) > maxMCPBytes {
			t.Fatalf("%s diagram JSON exceeds maxMCPBytes: %d", format, len(enc))
		}
	}

	// 4. graph_map trims Text lines when JSON escaping pushes Text over maxMCPBytes.
	var mapBuf strings.Builder
	for i := 0; i < 200; i++ {
		fmt.Fprintf(&mapBuf, "dir/%03d.go:\n  func %s\n", i, strings.Repeat("<", 80))
	}
	m := repoMap{Protocol: 1, Repo: "/repo", Tokens: 4000, Files: []mapFile{}, Text: mapBuf.String()}
	if err := fitMCPMapText(&m); err != nil {
		t.Fatalf("fitMCPMapText: %v", err)
	}
	if !m.Truncated || m.Text == "" {
		t.Fatalf("map text not trimmed cleanly: truncated=%v len=%d", m.Truncated, len(m.Text))
	}
	if enc, _ := json.Marshal(m); len(enc) > maxMCPBytes {
		t.Fatalf("map JSON exceeds maxMCPBytes: %d", len(enc))
	}
}

func TestMCPReadDBPoolGenerationRaceAndPanicRecovery(t *testing.T) {
	noFreshnessCache(t)
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dbFile := filepath.Join(t.TempDir(), "graph.db")
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package p\nfunc Alpha() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	runContextCLI(t, root, dbFile, "refresh")

	// 1. resetReadDB racing an in-flight acquireReadDB must prevent the stale
	// open from being cached and must close it when released.
	t.Run("reset_during_inflight_open", func(t *testing.T) {
		srv := newMCPServer(root, dbFile)
		defer srv.Close()
		entered := make(chan struct{})
		proceed := make(chan struct{})
		srv.openReadIndexFn = func(ctx context.Context, path string) (*sql.DB, error) {
			close(entered)
			<-proceed
			return openReadIndex(ctx, path)
		}
		type res struct {
			h   *sharedReadDB
			err error
		}
		done := make(chan res, 1)
		go func() {
			h, err := srv.acquireReadDB(context.Background())
			done <- res{h, err}
		}()
		<-entered
		srv.resetReadDB()
		close(proceed)
		r := <-done
		if r.err != nil {
			t.Fatalf("acquireReadDB: %v", r.err)
		}
		srv.readMu.Lock()
		cached := srv.readHandle
		dead, refs := r.h.dead, r.h.refs
		srv.readMu.Unlock()
		if cached != nil {
			t.Fatal("stale handle was installed after resetReadDB")
		}
		if !dead || refs != 1 {
			t.Fatalf("expected dead=true refs=1 for stale handle, got dead=%v refs=%d", dead, refs)
		}
		if err := r.h.db.Ping(); err != nil {
			t.Fatalf("stale handle closed prematurely before release: %v", err)
		}
		srv.releaseReadDB(r.h)
		if err := r.h.db.Ping(); err == nil {
			t.Fatal("stale handle DB was not closed after releaseReadDB")
		}
	})

	// 2. A newer handle installed after resetReadDB must never be overwritten
	// by an older slow open finishing later.
	t.Run("newer_handle_not_overwritten_by_stale_open", func(t *testing.T) {
		srv := newMCPServer(root, dbFile)
		defer srv.Close()
		entered := make(chan struct{})
		proceed := make(chan struct{})
		var staleDB *sql.DB
		var once sync.Once
		srv.openReadIndexFn = func(ctx context.Context, path string) (*sql.DB, error) {
			var slow bool
			once.Do(func() { slow = true })
			if slow {
				close(entered)
				<-proceed
				db, err := openReadIndex(ctx, path)
				staleDB = db
				return db, err
			}
			return openReadIndex(ctx, path)
		}
		done := make(chan *sharedReadDB, 1)
		go func() {
			h, err := srv.acquireReadDB(context.Background())
			if err != nil {
				t.Errorf("slow acquireReadDB: %v", err)
			}
			done <- h
		}()
		<-entered
		srv.resetReadDB()
		newer, err := srv.acquireReadDB(context.Background())
		if err != nil {
			t.Fatalf("newer acquireReadDB: %v", err)
		}
		close(proceed)
		hSlow := <-done
		srv.readMu.Lock()
		cached := srv.readHandle
		srv.readMu.Unlock()
		if cached != newer {
			t.Fatal("slow stale open overwrote newer readHandle")
		}
		if staleDB != nil && staleDB.Ping() == nil {
			t.Fatal("redundant stale DB was not closed when newer handle was reused")
		}
		srv.releaseReadDB(hSlow)
		srv.releaseReadDB(newer)
		srv.readMu.Lock()
		refs := newer.refs
		srv.readMu.Unlock()
		if refs != 0 {
			t.Fatalf("leaked refs on newer handle: %d", refs)
		}
	})

	// 3. Replacing the DB file while openReadIndex runs must prevent installing
	// a handle tied to the pre-replacement file.
	t.Run("file_replaced_during_open_not_installed", func(t *testing.T) {
		dir := t.TempDir()
		liveDB := filepath.Join(dir, "live.db")
		altDB := filepath.Join(dir, "alt.db")
		replacementDB := filepath.Join(dir, "replacement.db")
		runContextCLI(t, root, liveDB, "refresh")
		runContextCLI(t, root, altDB, "refresh")
		runContextCLI(t, root, replacementDB, "refresh")

		srv := newMCPServer(root, liveDB)
		defer srv.Close()
		srv.openReadIndexFn = func(ctx context.Context, _ string) (*sql.DB, error) {
			// Open altDB so liveDB has no open handle on Windows while we swap it.
			db, err := openReadIndex(ctx, altDB)
			if err != nil {
				return nil, err
			}
			if err := os.Remove(liveDB); err != nil {
				_ = db.Close()
				return nil, err
			}
			if err := os.Rename(replacementDB, liveDB); err != nil {
				_ = db.Close()
				return nil, err
			}
			return db, nil
		}
		h, err := srv.acquireReadDB(context.Background())
		if err != nil {
			t.Fatalf("acquireReadDB: %v", err)
		}
		released := false
		defer func() {
			if !released {
				srv.releaseReadDB(h)
			}
		}()
		srv.readMu.Lock()
		cached := srv.readHandle
		dead, refs := h.dead, h.refs
		srv.readMu.Unlock()
		if cached != nil {
			t.Fatal("handle opened across file replacement was installed into cache")
		}
		if !dead || refs != 1 {
			t.Fatalf("expected dead=true refs=1, got dead=%v refs=%d", dead, refs)
		}
		released = true
		srv.releaseReadDB(h)
		if err := h.db.Ping(); err == nil {
			t.Fatal("replaced-file handle DB was not closed after releaseReadDB")
		}
	})

	// 4. Panics inside withReadDB, freshness, and context must never leak refs.
	t.Run("panic_recovery_releases_refcount", func(t *testing.T) {
		prevDiag := mcpDiagnostics
		mcpDiagnostics = io.Discard
		t.Cleanup(func() { mcpDiagnostics = prevDiag })

		srv := newMCPServer(root, dbFile)
		defer srv.Close()

		// withReadDB panic with a real *sql.DB.
		func() {
			defer func() { _ = recover() }()
			_ = srv.withReadDB(context.Background(), func(*sql.DB) error {
				panic("simulated read panic")
			})
		}()
		srv.readMu.Lock()
		h := srv.readHandle
		if h == nil || h.refs != 0 {
			srv.readMu.Unlock()
			t.Fatalf("withReadDB panic leaked ref: handle=%v", h)
		}
		srv.readMu.Unlock()
		srv.resetReadDB()
		if err := h.db.Ping(); err == nil {
			t.Fatal("DB not closed on resetReadDB after recovered panic")
		}

		// Force CheckFreshness and codeContextFromDB to panic via a nil *sql.DB
		// returned by openReadIndexFn, verifying defer releaseReadDB runs in both.
		srv.openReadIndexFn = func(context.Context, string) (*sql.DB, error) {
			return nil, nil
		}
		func() {
			defer func() {
				if recover() == nil {
					t.Error("expected freshness to panic on nil DB")
				}
			}()
			_ = srv.freshness(context.Background())
		}()
		srv.readMu.Lock()
		if srv.readHandle == nil || srv.readHandle.refs != 0 {
			refs := -1
			if srv.readHandle != nil {
				refs = srv.readHandle.refs
			}
			srv.readMu.Unlock()
			t.Fatalf("freshness panic leaked refcount: %d", refs)
		}
		srv.readMu.Unlock()

		// Ensure context() with a cached freshness value reaches codeContextFromDB,
		// panics, is contained by containTool, and releases its readHandle ref.
		prevTTL := mcpFreshnessTTL
		mcpFreshnessTTL = 10 * time.Minute
		t.Cleanup(func() { mcpFreshnessTTL = prevTTL })
		srv.freshMu.Lock()
		srv.fresh = graph.Freshness{State: graph.FreshnessFresh}
		srv.freshAt = time.Now()
		srv.freshMu.Unlock()

		contained := containTool("graph_context", srv.context)
		if _, _, err := contained(context.Background(), nil, mcpContextInput{Query: "Alpha"}); err == nil {
			t.Fatal("expected contained error when context panicked")
		}
		srv.readMu.Lock()
		if srv.readHandle == nil || srv.readHandle.refs != 0 {
			refs := -1
			if srv.readHandle != nil {
				refs = srv.readHandle.refs
			}
			srv.readMu.Unlock()
			t.Fatalf("context panic leaked refcount: %d", refs)
		}
		srv.readMu.Unlock()
	})

	// 5. Concurrent acquireReadDB + resetReadDB + panic recovery stress under -race
	// must close every opened *sql.DB with zero leaked handles.
	t.Run("concurrent_stress_zero_leaked_handles", func(t *testing.T) {
		srv := newMCPServer(root, dbFile)
		var (
			openedMu sync.Mutex
			opened   []*sql.DB
		)
		srv.openReadIndexFn = func(ctx context.Context, path string) (*sql.DB, error) {
			db, err := openReadIndex(ctx, path)
			if err == nil {
				openedMu.Lock()
				opened = append(opened, db)
				openedMu.Unlock()
			}
			return db, err
		}

		var wg sync.WaitGroup
		for i := 0; i < 8; i++ {
			wg.Add(1)
			go func(id int) {
				defer wg.Done()
				for j := 0; j < 25; j++ {
					switch (id + j) % 4 {
					case 0:
						srv.resetReadDB()
					case 1:
						func() {
							defer func() { _ = recover() }()
							_ = srv.withReadDB(context.Background(), func(*sql.DB) error {
								panic("stress panic")
							})
						}()
					default:
						_ = srv.withReadDB(context.Background(), func(db *sql.DB) error {
							var n int
							return db.QueryRow("SELECT COUNT(*) FROM symbols").Scan(&n)
						})
					}
				}
			}(i)
		}
		wg.Wait()
		if err := srv.Close(); err != nil {
			t.Fatalf("Close: %v", err)
		}
		srv.readMu.Lock()
		leftover := srv.readHandle
		srv.readMu.Unlock()
		if leftover != nil {
			t.Fatal("readHandle not cleared after Close")
		}
		openedMu.Lock()
		defer openedMu.Unlock()
		if len(opened) == 0 {
			t.Fatal("expected at least one opened DB in stress test")
		}
		for i, db := range opened {
			if err := db.Ping(); err == nil {
				t.Fatalf("leaked open *sql.DB #%d after Close", i)
			}
		}
	})
}
