package cli

import (
	"context"
	"database/sql"

	"github.com/UseTrace-SI/trace-graph/internal/graph"
)

// publicSymbols shows symbol IDs without the repository hash. Every lookup
// is scoped to one repository, and selectors accept either form.
func publicSymbols(symbols []codeSymbol) []codeSymbol {
	for i := range symbols {
		symbols[i].ID = graph.UnscopedID(symbols[i].ID)
	}
	return symbols
}

// sqlLimit turns a limit below 1 into SQLite's unbounded LIMIT -1.
func sqlLimit(limit int) int {
	if limit < 1 {
		return -1
	}
	return limit
}

// lookupDefinitions lists the definitions of a symbol name in file and line
// order. A limit below 1 is unbounded.
func lookupDefinitions(ctx context.Context, db *sql.DB, repo, name string, limit int) ([]codeSymbol, error) {
	rows, err := db.QueryContext(ctx, "SELECT s.id,s.file,s.name,s.kind,s.line,COALESCE(sc.end_line,0),substr(COALESCE(s.signature,''),1,2048) FROM symbols s LEFT JOIN symbol_content sc ON sc.symbol_id=s.id WHERE s.name=? AND s.repo=? ORDER BY s.file,s.line,s.id LIMIT ?", name, repo, sqlLimit(limit))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	defs := []codeSymbol{}
	for rows.Next() {
		var s codeSymbol
		if err := rows.Scan(&s.ID, &s.File, &s.Name, &s.Kind, &s.Line, &s.EndLine, &s.Signature); err != nil {
			return nil, err
		}
		defs = append(defs, s)
	}
	return publicSymbols(defs), rows.Err()
}

// callerRef is a call or dispatch site that reaches a symbol. The embedded
// symbol is the caller's declaration (empty when an old index stored no
// target); Symbol is the caller name as written at the site, and CallFile and
// CallLine locate the site itself.
type callerRef struct {
	codeSymbol
	Symbol   string `json:"symbol"`
	CallFile string `json:"call_file"`
	CallLine int    `json:"call_line"`
}

type neighborsResult struct {
	Definitions []codeSymbol `json:"definitions"`
	Callers     []callerRef  `json:"callers"`
}

// lookupNeighbors lists the definitions of a symbol name or ID (with or
// without the repository hash) and the
// direct callers that reach them through resolved call and dispatch edges
// (or, for relations stored without a target record, calls of the same
// name). A limit below 1 is unbounded; it applies to each list.
func lookupNeighbors(ctx context.Context, db *sql.DB, repo, selector string, limit int) (neighborsResult, error) {
	result := neighborsResult{Definitions: []codeSymbol{}, Callers: []callerRef{}}
	scoped := graph.ScopedID(repo, selector)
	rows, err := db.QueryContext(ctx, "SELECT s.id,s.file,s.name,s.kind,s.line,COALESCE(sc.end_line,0),substr(COALESCE(s.signature,''),1,2048) FROM symbols s LEFT JOIN symbol_content sc ON sc.symbol_id=s.id WHERE (s.name=? OR s.id IN (?,?)) AND s.repo=? ORDER BY s.file,s.line,s.id LIMIT ?", selector, selector, scoped, repo, sqlLimit(limit))
	if err != nil {
		return result, err
	}
	for rows.Next() {
		var s codeSymbol
		if err := rows.Scan(&s.ID, &s.File, &s.Name, &s.Kind, &s.Line, &s.EndLine, &s.Signature); err != nil {
			rows.Close()
			return result, err
		}
		result.Definitions = append(result.Definitions, s)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return result, err
	}
	publicSymbols(result.Definitions)
	rows, err = db.QueryContext(ctx, `SELECT DISTINCT COALESCE(s.id,''),COALESCE(s.file,''),COALESCE(s.name,r.from_symbol),COALESCE(s.kind,''),COALESCE(s.line,0),COALESCE(sc.end_line,0),COALESCE(substr(s.signature,1,2048),''),r.from_symbol,r.file,r.line
 FROM relations r LEFT JOIN relation_targets t ON t.relation_id=r.id LEFT JOIN symbols s ON s.id=t.from_id LEFT JOIN symbol_content sc ON sc.symbol_id=s.id
 WHERE r.repo=? AND r.kind IN ('call','dispatch') AND (t.to_id IN (SELECT id FROM symbols WHERE repo=? AND (name=? OR id IN (?,?))) OR (t.relation_id IS NULL AND r.to_symbol=?)) ORDER BY r.file,r.line LIMIT ?`, repo, repo, selector, selector, scoped, selector, sqlLimit(limit))
	if err != nil {
		return result, err
	}
	defer rows.Close()
	for rows.Next() {
		var c callerRef
		if err := rows.Scan(&c.ID, &c.File, &c.Name, &c.Kind, &c.Line, &c.EndLine, &c.Signature, &c.Symbol, &c.CallFile, &c.CallLine); err != nil {
			return result, err
		}
		c.ID = graph.UnscopedID(c.ID)
		result.Callers = append(result.Callers, c)
	}
	return result, rows.Err()
}
