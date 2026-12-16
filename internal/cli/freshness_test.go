package cli

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/UseTrace-SI/trace-graph/internal/graph"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

func freshRepo(t *testing.T) (root, db string) {
	t.Helper()
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	compareTestGit(t, root, "init", "-q")
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package p\n\nfunc Alpha() {}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	return root, filepath.Join(t.TempDir(), "graph.db")
}

func noFreshnessCache(t *testing.T) {
	t.Helper()
	previous := mcpFreshnessTTL
	mcpFreshnessTTL = 0
	t.Cleanup(func() { mcpFreshnessTTL = previous })
}

func TestStatusReportsStaleAfterAnEdit(t *testing.T) {
	root, db := freshRepo(t)
	status := func() statusReport {
		t.Helper()
		var report statusReport
		if err := json.Unmarshal([]byte(runRoot(t, "--repo", root, "--db", db, "status", "--json")), &report); err != nil {
			t.Fatal(err)
		}
		return report
	}
	if got := status(); got.State != "missing_index" {
		t.Fatalf("before refresh: %+v", got)
	}
	if _, err := os.Stat(db); !os.IsNotExist(err) {
		t.Fatalf("status created the index: %v", err)
	}
	runRoot(t, "--repo", root, "--db", db, "refresh")
	if got := status(); got.State != "ready" {
		t.Fatalf("after refresh: %+v", got)
	}
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package p\n\nfunc Alpha() {}\n\nfunc Beta() {}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	got := status()
	if got.State != "stale" || got.Freshness.Changed != 1 || strings.Join(got.Freshness.Paths, ",") != "a.go" {
		t.Fatalf("after an edit: %+v", got)
	}
	if text := runRoot(t, "--repo", root, "--db", db, "status"); !strings.HasPrefix(text, "stale: 1 changed, 0 added and 0 removed") {
		t.Fatalf("text status: %q", text)
	}
	runRoot(t, "--repo", root, "--db", db, "refresh")
	if got := status(); got.State != "ready" {
		t.Fatalf("after second refresh: %+v", got)
	}
}

func TestMCPReportsFreshnessAndRefreshes(t *testing.T) {
	noFreshnessCache(t)
	root, db := freshRepo(t)
	runRoot(t, "--repo", root, "--db", db, "refresh")
	client := connectMCP(t, root, db)

	var symbols mcpSymbolsOutput
	if msg := callMCP(t, client, "graph_search", map[string]any{"query": "alpha"}, &symbols); msg != "" || symbols.Freshness == nil || symbols.Freshness.State != graph.FreshnessFresh {
		t.Fatalf("fresh search: %q %+v", msg, symbols.Freshness)
	}
	if err := os.WriteFile(filepath.Join(root, "b.go"), []byte("package p\n\nfunc Gamma() { Alpha() }\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if msg := callMCP(t, client, "graph_search", map[string]any{"query": "gamma"}, &symbols); msg != "" || len(symbols.Symbols) != 0 || symbols.Freshness.State != graph.FreshnessStale || symbols.Freshness.Added != 1 {
		t.Fatalf("stale search: %q %+v %+v", msg, symbols.Symbols, symbols.Freshness)
	}
	var code codeContext
	if msg := callMCP(t, client, "graph_context", map[string]any{"query": "alpha"}, &code); msg != "" || code.Status != "ready" || code.Freshness == nil || code.Freshness.State != graph.FreshnessStale {
		t.Fatalf("stale context: %q %+v", msg, code.Freshness)
	}
	var impact impactReport
	if msg := callMCP(t, client, "graph_impact", map[string]any{"symbol": "Alpha"}, &impact); msg != "" || impact.Freshness == nil || impact.Freshness.State != graph.FreshnessStale {
		t.Fatalf("stale impact: %q %+v", msg, impact.Freshness)
	}

	var refreshed mcpRefreshOutput
	if msg := callMCP(t, client, "graph_refresh", map[string]any{"max_seconds": 30}, &refreshed); msg != "" || refreshed.Status != "ready" || refreshed.Analyzed != 1 || refreshed.Freshness == nil || refreshed.Freshness.State != graph.FreshnessFresh {
		t.Fatalf("refresh: %q %+v %+v", msg, refreshed, refreshed.Freshness)
	}
	if msg := callMCP(t, client, "graph_search", map[string]any{"query": "gamma"}, &symbols); msg != "" || len(symbols.Symbols) != 1 || symbols.Freshness.State != graph.FreshnessFresh {
		t.Fatalf("search after refresh: %q %+v %+v", msg, symbols.Symbols, symbols.Freshness)
	}
	if msg := callMCP(t, client, "graph_refresh", map[string]any{"max_seconds": 61}, &refreshed); !strings.Contains(msg, "max_seconds must be 1-60") {
		t.Fatalf("unbounded refresh accepted: %q", msg)
	}
}

func TestMCPAutoRefresh(t *testing.T) {
	noFreshnessCache(t)
	root, db := freshRepo(t)
	serverTransport, clientTransport := mcp.NewInMemoryTransports()
	srv := newMCPServerOptions(root, db, mcpOptions{autoRefresh: true})
	t.Cleanup(func() { srv.Close() })
	server, err := srv.Connect(context.Background(), serverTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { server.Close() })
	client, err := mcp.NewClient(&mcp.Implementation{Name: "test"}, nil).Connect(context.Background(), clientTransport, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { client.Close() })

	// A missing index is built before the first lookup.
	var symbols mcpSymbolsOutput
	if msg := callMCP(t, client, "graph_search", map[string]any{"query": "alpha"}, &symbols); msg != "" || len(symbols.Symbols) != 1 || symbols.Freshness.State != graph.FreshnessFresh {
		t.Fatalf("auto refresh of a missing index: %q %+v %+v", msg, symbols.Symbols, symbols.Freshness)
	}
	// Stat keys of files written this instant are never trusted, so the
	// edit below is detected even within one timestamp tick.
	time.Sleep(10 * time.Millisecond)
	if err := os.WriteFile(filepath.Join(root, "a.go"), []byte("package p\n\nfunc Alpha() {}\n\nfunc Delta() {}\n"), 0644); err != nil {
		t.Fatal(err)
	}
	if msg := callMCP(t, client, "graph_def", map[string]any{"name": "Delta"}, &symbols); msg != "" || len(symbols.Symbols) != 1 || symbols.Freshness.State != graph.FreshnessFresh {
		t.Fatalf("auto refresh of a stale index: %q %+v %+v", msg, symbols.Symbols, symbols.Freshness)
	}
}
