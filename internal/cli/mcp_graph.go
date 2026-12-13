package cli

import (
	"context"
	"fmt"

	"github.com/UseTrace-SI/trace-graph/internal/graph"
	"github.com/modelcontextprotocol/go-sdk/mcp"
)

// ---------- dead code ----------

type mcpDeadCodeInput struct {
	IncludeLowConfidence bool     `json:"include_low_confidence,omitempty" jsonschema:"also list low-confidence results"`
	Exclude              []string `json:"exclude,omitempty" jsonschema:"file globs or directory prefixes to skip (at most 16)"`
	Limit                int      `json:"limit,omitempty" jsonschema:"maximum symbols, 1-200 (default 50)"`
}

type mcpDeadCodeOutput struct {
	Repo                 string           `json:"repo"`
	Symbols              []deadSymbol     `json:"symbols"`
	LowConfidenceOmitted int              `json:"low_confidence_omitted"`
	Truncated            bool             `json:"truncated"`
	Freshness            *graph.Freshness `json:"freshness,omitempty"`
}

func (s *mcpServer) deadCode(ctx context.Context, _ *mcp.CallToolRequest, in mcpDeadCodeInput) (*mcp.CallToolResult, mcpDeadCodeOutput, error) {
	limit, err := mcpLimit(in.Limit, 50, 200)
	if err != nil {
		return nil, mcpDeadCodeOutput{}, err
	}
	if len(in.Exclude) > 16 {
		return nil, mcpDeadCodeOutput{}, fmt.Errorf("at most 16 exclude patterns")
	}
	for _, pattern := range in.Exclude {
		if len(pattern) > 1024 {
			return nil, mcpDeadCodeOutput{}, fmt.Errorf("exclude pattern exceeds 1024 bytes")
		}
	}
	fresh := s.prepare(ctx)
	ctx, cancel := context.WithTimeout(ctx, mcpToolTimeout)
	defer cancel()
	db, err := openReadIndex(s.db)
	if err != nil {
		return nil, mcpDeadCodeOutput{}, err
	}
	defer db.Close()
	if err := requireRepoState(ctx, db, s.repo); err != nil {
		return nil, mcpDeadCodeOutput{}, err
	}
	report, err := deadCode(ctx, db, s.repo, in.IncludeLowConfidence, in.Exclude)
	if err != nil {
		return nil, mcpDeadCodeOutput{}, err
	}
	out := mcpDeadCodeOutput{Repo: s.repo, Symbols: report.Symbols, LowConfidenceOmitted: report.LowConfidenceOmitted, Freshness: fresh}
	if len(out.Symbols) > limit {
		out.Symbols, out.Truncated = out.Symbols[:limit], true
	}
	return nil, out, fitMCP(&out, func() bool { return dropLast(&out.Symbols, &out.Truncated) })
}

// ---------- boundaries ----------

type mcpBoundariesInput struct {
	Limit int `json:"limit,omitempty" jsonschema:"maximum boundaries and cross-boundary calls each, 1-200 (default 50)"`
}

type mcpBoundariesOutput struct {
	Repo               string              `json:"repo"`
	Boundaries         []boundaryInfo      `json:"boundaries"`
	CrossBoundaryCalls []crossBoundaryCall `json:"cross_boundary_calls"`
	Truncated          bool                `json:"truncated"`
	Freshness          *graph.Freshness    `json:"freshness,omitempty"`
}

func (s *mcpServer) boundaries(ctx context.Context, _ *mcp.CallToolRequest, in mcpBoundariesInput) (*mcp.CallToolResult, mcpBoundariesOutput, error) {
	limit, err := mcpLimit(in.Limit, 50, 200)
	if err != nil {
		return nil, mcpBoundariesOutput{}, err
	}
	fresh := s.prepare(ctx)
	ctx, cancel := context.WithTimeout(ctx, mcpToolTimeout)
	defer cancel()
	db, err := openReadIndex(s.db)
	if err != nil {
		return nil, mcpBoundariesOutput{}, err
	}
	defer db.Close()
	if err := requireRepoState(ctx, db, s.repo); err != nil {
		return nil, mcpBoundariesOutput{}, err
	}
	report, err := boundaries(ctx, db, s.repo, limit)
	if err != nil {
		return nil, mcpBoundariesOutput{}, err
	}
	out := mcpBoundariesOutput{Repo: s.repo, Boundaries: report.Boundaries, CrossBoundaryCalls: report.CrossBoundaryCalls, Truncated: report.Truncated, Freshness: fresh}
	return nil, out, fitMCP(&out, func() bool {
		return dropLast(&out.CrossBoundaryCalls, &out.Truncated) || dropLast(&out.Boundaries, &out.Truncated)
	})
}

// ---------- complexity ----------

type mcpComplexityInput struct {
	Limit int `json:"limit,omitempty" jsonschema:"maximum symbols, 1-200 (default 50)"`
}

type mcpComplexityOutput struct {
	Repo      string            `json:"repo"`
	Metric    string            `json:"metric"`
	Symbols   []complexityEntry `json:"symbols"`
	Truncated bool              `json:"truncated"`
	Freshness *graph.Freshness  `json:"freshness,omitempty"`
}

func (s *mcpServer) complexity(ctx context.Context, _ *mcp.CallToolRequest, in mcpComplexityInput) (*mcp.CallToolResult, mcpComplexityOutput, error) {
	limit, err := mcpLimit(in.Limit, 50, 200)
	if err != nil {
		return nil, mcpComplexityOutput{}, err
	}
	fresh := s.prepare(ctx)
	ctx, cancel := context.WithTimeout(ctx, mcpToolTimeout)
	defer cancel()
	db, err := openReadIndex(s.db)
	if err != nil {
		return nil, mcpComplexityOutput{}, err
	}
	defer db.Close()
	if err := requireRepoState(ctx, db, s.repo); err != nil {
		return nil, mcpComplexityOutput{}, err
	}
	report, err := complexity(ctx, db, s.repo, limit)
	if err != nil {
		return nil, mcpComplexityOutput{}, err
	}
	out := mcpComplexityOutput{Repo: s.repo, Metric: report.Metric, Symbols: report.Symbols, Truncated: report.Truncated, Freshness: fresh}
	return nil, out, fitMCP(&out, func() bool { return dropLast(&out.Symbols, &out.Truncated) })
}

// ---------- diagram ----------

type mcpDiagramInput struct {
	Format string `json:"format,omitempty" jsonschema:"mermaid (default) or dot"`
	Limit  int    `json:"limit,omitempty" jsonschema:"maximum diagram nodes, 1-500 (default 200)"`
}

type mcpDiagramOutput struct {
	Repo      string           `json:"repo"`
	Format    string           `json:"format"`
	Diagram   string           `json:"diagram"`
	Truncated bool             `json:"truncated"`
	Freshness *graph.Freshness `json:"freshness,omitempty"`
}

func (s *mcpServer) diagram(ctx context.Context, _ *mcp.CallToolRequest, in mcpDiagramInput) (*mcp.CallToolResult, mcpDiagramOutput, error) {
	limit, err := mcpLimit(in.Limit, 200, 500)
	if err != nil {
		return nil, mcpDiagramOutput{}, err
	}
	if in.Format == "" {
		in.Format = "mermaid"
	}
	if !diagramFormats[in.Format] {
		return nil, mcpDiagramOutput{}, fmt.Errorf("format must be mermaid or dot")
	}
	fresh := s.prepare(ctx)
	ctx, cancel := context.WithTimeout(ctx, mcpToolTimeout)
	defer cancel()
	db, err := openReadIndex(s.db)
	if err != nil {
		return nil, mcpDiagramOutput{}, err
	}
	defer db.Close()
	data, err := loadVizData(ctx, db, s.repo)
	if err != nil {
		return nil, mcpDiagramOutput{}, err
	}
	// Leave room for the JSON envelope and escaping inside maxMCPBytes.
	text, truncated, err := renderDiagram(data, in.Format, limit, maxMCPBytes/3)
	if err != nil {
		return nil, mcpDiagramOutput{}, err
	}
	out := mcpDiagramOutput{Repo: s.repo, Format: in.Format, Diagram: text, Truncated: truncated, Freshness: fresh}
	return nil, out, fitMCP(&out, func() bool { return false })
}

// ---------- ad hoc query ----------

type mcpQueryInput struct {
	Query string   `json:"query,omitempty" jsonschema:"optional ranked symbol words"`
	Where []string `json:"where,omitempty" jsonschema:"filters field<op>value, e.g. kind=func or line>=100 (at most 8, ANDed)"`
	Limit int      `json:"limit,omitempty" jsonschema:"maximum symbols, 1-200 (default 50)"`
}

func (s *mcpServer) query(ctx context.Context, _ *mcp.CallToolRequest, in mcpQueryInput) (*mcp.CallToolResult, mcpSymbolsOutput, error) {
	limit, err := mcpLimit(in.Limit, 50, 200)
	if err != nil {
		return nil, mcpSymbolsOutput{}, err
	}
	if len(in.Query) > 4096 {
		return nil, mcpSymbolsOutput{}, fmt.Errorf("query exceeds 4096 bytes")
	}
	if len(in.Where) > maxWhereClauses {
		return nil, mcpSymbolsOutput{}, fmt.Errorf("at most %d where clauses", maxWhereClauses)
	}
	if len(in.Query) == 0 && len(in.Where) == 0 {
		return nil, mcpSymbolsOutput{}, fmt.Errorf("query needs words or where clauses")
	}
	if _, err := parseWheres(in.Where); err != nil {
		return nil, mcpSymbolsOutput{}, err
	}
	fresh := s.prepare(ctx)
	ctx, cancel := context.WithTimeout(ctx, mcpToolTimeout)
	defer cancel()
	db, err := openReadIndex(s.db)
	if err != nil {
		return nil, mcpSymbolsOutput{}, err
	}
	defer db.Close()
	if err := requireRepoState(ctx, db, s.repo); err != nil {
		return nil, mcpSymbolsOutput{}, err
	}
	symbols, err := querySymbols(ctx, db, s.repo, in.Query, in.Where, limit+1)
	if err != nil {
		return nil, mcpSymbolsOutput{}, err
	}
	out := mcpSymbolsOutput{Repo: s.repo, Symbols: publicSymbols(symbols), Freshness: fresh}
	if len(out.Symbols) > limit {
		out.Symbols, out.Truncated = out.Symbols[:limit], true
	}
	return nil, out, fitMCP(&out, func() bool { return dropLast(&out.Symbols, &out.Truncated) })
}

// ---------- repository map ----------

type mcpMapInput struct {
	Tokens int `json:"tokens,omitempty" jsonschema:"token budget, 1-4000 (default 1000)"`
}

func (s *mcpServer) mapTool(ctx context.Context, _ *mcp.CallToolRequest, in mcpMapInput) (*mcp.CallToolResult, repoMap, error) {
	tokens := in.Tokens
	if tokens == 0 {
		tokens = 1000
	}
	if tokens < 1 || tokens > 4000 {
		return nil, repoMap{}, fmt.Errorf("tokens must be 1-4000")
	}
	fresh := s.prepare(ctx)
	ctx, cancel := context.WithTimeout(ctx, mcpToolTimeout)
	defer cancel()
	db, err := openReadIndex(s.db)
	if err != nil {
		return nil, repoMap{}, err
	}
	defer db.Close()
	if err := requireRepoState(ctx, db, s.repo); err != nil {
		return nil, repoMap{}, err
	}
	out, err := repoMapFor(ctx, db, s.repo, tokens)
	if err != nil {
		return nil, repoMap{}, err
	}
	out.Freshness = fresh
	// Text is the map; file entries are a convenience that can be dropped
	// if the encoded result would exceed the byte bound.
	return nil, out, fitMCP(&out, func() bool { return dropLast(&out.Files, &out.Truncated) })
}
