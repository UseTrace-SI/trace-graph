package cli

import (
	"context"
	"database/sql"
	"fmt"
	"strconv"
	"strings"

	"github.com/UseTrace-SI/trace-graph/internal/store"
)

// maxWhereClauses bounds one ad hoc query's filter list.
const maxWhereClauses = 8

// maxWhereValue bounds one filter value.
const maxWhereValue = 1024

// whereClause is one parsed --where filter over the symbols table.
type whereClause struct {
	Field string
	Op    string
	Text  string
	Line  int
}

// whereColumns is the complete set of filterable fields. Nothing else
// reaches SQL, so the ad hoc surface cannot name another table or column.
var whereColumns = map[string]string{
	"file": "s.file",
	"name": "s.name",
	"kind": "s.kind",
	"line": "s.line",
}

// parseWhere parses field<op>value, for example kind=func or line>=100.
// String fields accept = and !=; line accepts =, !=, <, <=, > and >=.
func parseWhere(text string) (whereClause, error) {
	text = strings.TrimSpace(text)
	if text == "" {
		return whereClause{}, fmt.Errorf("where clause is empty (want field=value)")
	}
	if len(text) > maxWhereValue {
		return whereClause{}, fmt.Errorf("where clause exceeds %d bytes", maxWhereValue)
	}
	var clause whereClause
	idx := -1
	for _, op := range []string{"!=", ">=", "<=", "=", ">", "<"} {
		i := strings.Index(text, op)
		if i < 0 {
			continue
		}
		// Take the earliest operator; at the same position prefer the
		// longer one, so >= wins over > and != over =.
		if idx < 0 || i < idx || (i == idx && len(op) > len(clause.Op)) {
			clause.Op, idx = op, i
		}
	}
	if idx < 0 {
		return whereClause{}, fmt.Errorf("where clause %q has no operator (want =, !=, <, <=, > or >=)", text)
	}
	clause.Field = strings.ToLower(strings.TrimSpace(text[:idx]))
	value := strings.TrimSpace(text[idx+len(clause.Op):])
	if len(value) >= 2 && (value[0] == '\'' || value[0] == '"') && value[len(value)-1] == value[0] {
		value = value[1 : len(value)-1]
	}
	if _, ok := whereColumns[clause.Field]; !ok {
		return whereClause{}, fmt.Errorf("unknown where field %q (want file, name, kind or line)", clause.Field)
	}
	if value == "" {
		return whereClause{}, fmt.Errorf("where clause %q has an empty value", text)
	}
	if clause.Field == "line" {
		line, err := strconv.Atoi(value)
		if err != nil || line < 0 {
			return whereClause{}, fmt.Errorf("where line value %q must be a non-negative integer", value)
		}
		clause.Line = line
		return clause, nil
	}
	if clause.Op != "=" && clause.Op != "!=" {
		return whereClause{}, fmt.Errorf("where field %q supports only = and != (got %s)", clause.Field, clause.Op)
	}
	clause.Text = value
	return clause, nil
}

// whereSQL renders parsed clauses as SQL over symbols aliased s, with
// placeholders and arguments. It returns an empty string for no clauses.
func whereSQL(clauses []whereClause) (string, []any) {
	var sqlText strings.Builder
	var args []any
	for _, clause := range clauses {
		sqlText.WriteString(" AND " + whereColumns[clause.Field] + " " + clause.Op + " ?")
		if clause.Field == "line" {
			args = append(args, clause.Line)
		} else {
			args = append(args, clause.Text)
		}
	}
	return sqlText.String(), args
}

// parseWheres parses a list of filters and enforces the clause budget.
func parseWheres(wheres []string) ([]whereClause, error) {
	if len(wheres) > maxWhereClauses {
		return nil, fmt.Errorf("at most %d where clauses", maxWhereClauses)
	}
	clauses := make([]whereClause, 0, len(wheres))
	for _, text := range wheres {
		clause, err := parseWhere(text)
		if err != nil {
			return nil, err
		}
		clauses = append(clauses, clause)
	}
	return clauses, nil
}

// querySymbols answers a read-only symbol query: optional ranked words plus
// optional equality/comparison filters. limit is always applied by the
// caller (SQL LIMIT -1 means unbounded).
func querySymbols(ctx context.Context, db *sql.DB, repo, text string, wheres []string, limit int) ([]codeSymbol, error) {
	clauses, err := parseWheres(wheres)
	if err != nil {
		return nil, err
	}
	words, err := store.QueryWords(text)
	if err != nil {
		return nil, err
	}
	if len(words) == 0 && len(clauses) == 0 {
		// Punctuation-only words used to match nothing; keep that.
		return []codeSymbol{}, nil
	}
	q := "SELECT s.id,s.file,s.name,s.kind,s.line,COALESCE(sc.end_line,0),substr(COALESCE(s.signature,''),1,2048) FROM symbols s"
	var args, orderArgs []any
	order := "s.file,s.line,s.id"
	if len(words) > 0 {
		schema, err := indexSchema(ctx, db)
		if err != nil {
			return nil, err
		}
		search, ok, err := store.NewSymbolSearch(text, schema)
		if err != nil {
			return nil, err
		}
		if !ok {
			return []codeSymbol{}, nil
		}
		q += " JOIN symbol_fts ON symbol_fts.rowid=s.rowid LEFT JOIN symbol_content sc ON sc.symbol_id=s.id WHERE symbol_fts MATCH ? AND s.repo=?"
		args = append(args, search.Match, repo)
		order, orderArgs = search.OrderBy, search.OrderArgs
	} else {
		q += " LEFT JOIN symbol_content sc ON sc.symbol_id=s.id WHERE s.repo=?"
		args = append(args, repo)
	}
	whereText, whereArgs := whereSQL(clauses)
	q += whereText
	args = append(args, whereArgs...)
	args = append(args, orderArgs...)
	q += " ORDER BY " + order + " LIMIT ?"
	args = append(args, sqlLimit(limit))
	rows, err := db.QueryContext(ctx, q, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	symbols := []codeSymbol{}
	for rows.Next() {
		var s codeSymbol
		if err := rows.Scan(&s.ID, &s.File, &s.Name, &s.Kind, &s.Line, &s.EndLine, &s.Signature); err != nil {
			return nil, err
		}
		symbols = append(symbols, s)
	}
	return symbols, rows.Err()
}
