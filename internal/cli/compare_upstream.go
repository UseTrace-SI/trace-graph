package cli

import (
	"context"
	"database/sql"
	"path"
	"slices"
	"strings"

	"github.com/UseTrace-SI/trace-graph/internal/graph"
)

const revisionUpstreamDepth = 3
const revisionUpstreamNodes = 24
const revisionUpstreamPaths = 3 // Per category and side.

type revisionCallCoverage struct {
	Observed    int                         `json:"observed"`
	Resolved    int                         `json:"resolved"`
	ByExtension []revisionExtensionCoverage `json:"by_extension,omitempty"`
}

type revisionExtensionCoverage struct {
	Extension           string `json:"extension"`
	Observed            int    `json:"observed"`
	Resolved            int    `json:"resolved"`
	Typed               int    `json:"typed"`
	Dynamic             int    `json:"dynamic"`
	BuiltinOrConversion int    `json:"builtin_or_conversion"`
}

func revisionCallCoverageFor(ctx context.Context, db *sql.DB) (revisionCallCoverage, error) {
	var coverage revisionCallCoverage
	rows, err := db.QueryContext(ctx, `
		SELECT r.file, count(*), count(t.to_id),
			count(CASE WHEN t.to_id IS NOT NULL AND t.resolution='typed' THEN 1 END),
			count(CASE WHEN t.to_id IS NULL AND t.resolution='dynamic' THEN 1 END),
			count(CASE WHEN t.to_id IS NULL AND t.resolution='builtin_or_conversion' THEN 1 END)
		FROM relations r LEFT JOIN relation_targets t ON t.relation_id=r.id
		WHERE r.repo=? AND r.kind='call' GROUP BY r.file`, repoPath)
	if err != nil {
		return coverage, err
	}
	defer rows.Close()
	extensions := map[string]revisionExtensionCoverage{}
	for rows.Next() {
		var file string
		var counts revisionExtensionCoverage
		if err := rows.Scan(&file, &counts.Observed, &counts.Resolved, &counts.Typed, &counts.Dynamic, &counts.BuiltinOrConversion); err != nil {
			return coverage, err
		}
		extension := strings.ToLower(path.Ext(file))
		total := extensions[extension]
		total.Extension = extension
		total.Observed += counts.Observed
		total.Resolved += counts.Resolved
		total.Typed += counts.Typed
		total.Dynamic += counts.Dynamic
		total.BuiltinOrConversion += counts.BuiltinOrConversion
		extensions[extension] = total
		coverage.Observed += counts.Observed
		coverage.Resolved += counts.Resolved
	}
	for _, entry := range extensions {
		coverage.ByExtension = append(coverage.ByExtension, entry)
	}
	slices.SortFunc(coverage.ByExtension, func(a, b revisionExtensionCoverage) int { return strings.Compare(a.Extension, b.Extension) })
	return coverage, rows.Err()
}

// Each path contains caller declarations, nearest to the changed symbol first.
// The root symbol is already present on the enclosing revision side.
type revisionUpstream struct {
	Paths       [][]revisionCaller  `json:"paths,omitempty"`
	TestPaths   [][]revisionCaller  `json:"test_paths,omitempty"`
	JSTestPaths [][]revisionCaller  `json:"js_test_paths,omitempty"` // older CLI builds allow only Go files in test_paths
	RouteTests  []revisionRouteTest `json:"route_tests,omitempty"`
	Truncated   bool                `json:"truncated"`
}

type revisionRouteTest struct {
	File   string `json:"file"`
	Line   int    `json:"line"`
	Method string `json:"method,omitempty"`
}

func addRevisionUpstream(ctx context.Context, base, head *sql.DB, changes []revisionEvidenceChange) (bool, error) {
	baseTx, err := base.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ctx.Err() != nil, errUnlessCancelled(ctx, err)
	}
	defer baseTx.Rollback()
	headTx, err := head.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return ctx.Err() != nil, errUnlessCancelled(ctx, err)
	}
	defer headTx.Rollback()
	for _, change := range changes {
		for _, item := range []struct {
			tx   *sql.Tx
			side *revisionEvidenceSide
		}{{baseTx, change.Base}, {headTx, change.Head}} {
			if ctx.Err() != nil {
				return true, nil
			}
			if item.side == nil {
				continue
			}
			out := impactReport{Symbol: item.side.symbol}
			if len(item.side.Callers) != 0 {
				if err := expandImpact(ctx, item.tx, &out, repoPath, "callers", revisionUpstreamDepth, revisionUpstreamNodes); err != nil {
					return false, err
				}
				item.side.Upstream = summarizeRevisionUpstream(out)
			}
			if out.DeadlineExceeded {
				return true, nil
			}
			tests, err := revisionRouteTests(ctx, item.tx, item.side.symbol.ID)
			if err != nil {
				return ctx.Err() != nil, errUnlessCancelled(ctx, err)
			}
			if len(tests) != 0 {
				if item.side.Upstream == nil {
					item.side.Upstream = &revisionUpstream{}
				}
				item.side.Upstream.Truncated = item.side.Upstream.Truncated || len(tests) > revisionUpstreamPaths
				item.side.Upstream.RouteTests = tests[:min(len(tests), revisionUpstreamPaths)]
			}
			if ctx.Err() != nil {
				return true, nil
			}
		}
	}
	return false, nil
}

func revisionRouteTests(ctx context.Context, tx *sql.Tx, id string) ([]revisionRouteTest, error) {
	rows, err := tx.QueryContext(ctx, `
		SELECT file,line,to_symbol FROM (
			SELECT r.file,r.line,r.to_symbol,
			ROW_NUMBER() OVER (PARTITION BY r.file ORDER BY r.to_symbol='HTTP path match',r.line,r.id) AS rank
			FROM relation_targets t CROSS JOIN relations r ON r.id=t.relation_id
			WHERE t.to_id=? AND r.repo=? AND r.kind='route_test'
		) WHERE rank=1 ORDER BY to_symbol='HTTP path match',file LIMIT ?`, id, repoPath, revisionUpstreamPaths+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var tests []revisionRouteTest
	for rows.Next() {
		var test revisionRouteTest
		var label string
		if err := rows.Scan(&test.File, &test.Line, &label); err != nil {
			return nil, err
		}
		if method, ok := strings.CutSuffix(strings.TrimPrefix(label, "HTTP "), " path match"); ok {
			test.Method = method
		}
		tests = append(tests, test)
	}
	return tests, rows.Err()
}

func errUnlessCancelled(ctx context.Context, err error) error {
	if ctx.Err() != nil {
		return nil
	}
	return err
}

func summarizeRevisionUpstream(out impactReport) *revisionUpstream {
	upstream := &revisionUpstream{Truncated: out.Truncated}
	paths := make(map[string][]revisionCaller, len(out.Nodes))
	testFiles := map[string]bool{}
	for _, node := range out.Nodes {
		chain := append(append([]revisionCaller(nil), paths[node.Via]...), revisionCaller{File: node.File, Name: node.Name, Line: node.Line})
		paths[node.ID] = chain
		goTest, jsTest := strings.HasSuffix(node.File, "_test.go"), graph.IsJSTestFile(node.File)
		switch {
		case goTest || jsTest:
			if testFiles[node.File] {
				continue
			}
			testFiles[node.File] = true
			if len(upstream.TestPaths)+len(upstream.JSTestPaths) == revisionUpstreamPaths {
				upstream.Truncated = true
				continue
			}
			if goTest {
				upstream.TestPaths = append(upstream.TestPaths, chain)
			} else {
				upstream.JSTestPaths = append(upstream.JSTestPaths, chain)
			}
		case node.Distance > 1:
			if len(upstream.Paths) == revisionUpstreamPaths {
				upstream.Truncated = true
				continue
			}
			upstream.Paths = append(upstream.Paths, chain)
		}
	}
	return upstream
}
