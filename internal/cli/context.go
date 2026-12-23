package cli

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/UseTrace-SI/trace-graph/internal/graph"
	"github.com/spf13/cobra"
)

func refreshCmd() *cobra.Command {
	return &cobra.Command{Use: "refresh", Short: "Index the repository and return protocol-1 JSON", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		db, err := openDB()
		if err != nil {
			return err
		}
		defer db.Close()
		report, err := graph.AnalyzeRepoReport(cmd.Context(), repoPath, db)
		if err != nil {
			return err
		}
		out := map[string]any{"protocol": 1, "status": "ready", "symbols_updated": report.Symbols}
		if len(report.Warnings) > 0 {
			out["file_warnings"] = report.Warnings
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(out)
	}}
}

type codeContext struct {
	Protocol  int            `json:"protocol"`
	Status    string         `json:"status"`
	Repo      string         `json:"repo"`
	IndexedAt int64          `json:"indexed_at,omitempty"`
	Symbols   []codeSymbol   `json:"symbols"`
	Relations []codeRelation `json:"relations"`
	Analysis  graph.Analysis `json:"analysis"`
	// Truncated marks a result shortened to fit an output bound, or a
	// semantic search that ran out of time.
	Truncated bool `json:"truncated,omitempty"`
	// Freshness is reported by the MCP server only; the CLI protocol-1
	// status values stay ready, missing_index and needs_refresh.
	Freshness *graph.Freshness `json:"freshness,omitempty"`
}

type codeSymbol struct {
	ID        string `json:"id"`
	File      string `json:"file"`
	Name      string `json:"name"`
	Kind      string `json:"kind"`
	Line      int    `json:"line"`
	EndLine   int    `json:"end_line,omitempty"`
	Signature string `json:"signature"`
}

type codeRelation struct {
	FromID     string `json:"from_symbol_id,omitempty"`
	ToID       string `json:"to_symbol_id,omitempty"`
	Resolution string `json:"resolution"`
	From       string `json:"from_symbol"`
	To         string `json:"to_symbol"`
	Kind       string `json:"kind"`
	File       string `json:"file"`
	Line       int    `json:"line"`
}

func hasVolumePrefix(raw string) bool {
	if filepath.VolumeName(raw) != "" {
		return true
	}
	return len(raw) >= 2 && ((raw[0] >= 'a' && raw[0] <= 'z') || (raw[0] >= 'A' && raw[0] <= 'Z')) && raw[1] == ':'
}

// repositoryPath cleans an optional repository-relative path and refuses
// absolute paths, drive-qualified paths and paths leaving the repository.
func repositoryPath(raw string) (string, error) {
	if raw == "" {
		return "", nil
	}
	if hasVolumePrefix(raw) {
		return "", fmt.Errorf("path must be relative to the repository")
	}
	path := filepath.ToSlash(filepath.Clean(raw))
	if filepath.IsAbs(path) || strings.HasPrefix(path, "/") || path == ".." || strings.HasPrefix(path, "../") {
		return "", fmt.Errorf("path must be relative to the repository")
	}
	return path, nil
}

// codeContextFor reads bounded protocol-1 code context from the index at
// dbFile without creating or migrating it.
func codeContextFor(ctx context.Context, dbFile, repo, path, query string, limit int, semantic bool) (codeContext, error) {
	if len(path) > 4096 || len(query) > 4096 {
		return codeContext{}, fmt.Errorf("context path or query exceeds 4096 bytes")
	}
	path, err := repositoryPath(path)
	if err != nil {
		return codeContext{}, err
	}
	if _, err := os.Stat(dbFile); os.IsNotExist(err) {
		return codeContext{Analysis: graph.Capabilities(), Protocol: 1, Status: "missing_index", Repo: repo, Symbols: []codeSymbol{}, Relations: []codeRelation{}}, nil
	} else if err != nil {
		return codeContext{}, err
	}
	db, err := openReadIndex(ctx, dbFile)
	if err != nil {
		return codeContext{}, err
	}
	defer db.Close()
	return codeContextFromDB(ctx, db, repo, path, query, limit, semantic)
}

func codeContextFromDB(ctx context.Context, db *sql.DB, repo, path, query string, limit int, semantic bool) (codeContext, error) {
	out := codeContext{Analysis: graph.Capabilities(), Protocol: 1, Status: "missing_index", Repo: repo, Symbols: []codeSymbol{}, Relations: []codeRelation{}}
	var exists int
	if err := db.QueryRowContext(ctx, "SELECT COUNT(*) FROM sqlite_master WHERE type='table' AND name='repo_state'").Scan(&exists); err != nil {
		return codeContext{}, err
	}
	if exists == 0 {
		out.Status = "needs_refresh"
		return out, nil
	}
	if err := db.QueryRowContext(ctx, "SELECT indexed_at FROM repo_state WHERE repo=?", repo).Scan(&out.IndexedAt); err == sql.ErrNoRows {
		return out, nil
	} else if err != nil {
		return codeContext{}, err
	}
	if limit <= 0 || limit > 50 {
		limit = 20
	}
	trimmedQuery := strings.TrimSpace(query)
	if semantic && trimmedQuery != "" {
		symbols, err := semanticSymbols(ctx, db, repo, query, path, limit)
		if err != nil {
			return codeContext{}, err
		}
		out.Symbols = append(out.Symbols, symbols...)
		// Without this, an unfinished search looks like one without matches.
		out.Truncated = ctx.Err() != nil
	} else if trimmedQuery != "" {
		// FTS and path filters are applied together; a supplied --path
		// must not silently discard --query. Punctuation-only queries have
		// no searchable tokens and match nothing cleanly without erroring.
		symbols, ok, err := searchSymbols(ctx, db, repo, query, path, limit)
		if err != nil {
			return codeContext{}, err
		}
		if ok {
			out.Symbols = append(out.Symbols, symbols...)
		}
	} else {
		q := `SELECT s.id,s.file,s.name,s.kind,s.line,COALESCE(sc.end_line,0),substr(COALESCE(s.signature,''),1,2048) FROM symbols s LEFT JOIN symbol_content sc ON sc.symbol_id=s.id WHERE s.repo=?`
		args := []any{repo}
		if path != "" {
			q += ` AND s.file=?`
			args = append(args, path)
		}
		q += ` ORDER BY s.file,s.line,s.id LIMIT ?`
		args = append(args, limit)
		rows, err := db.QueryContext(ctx, q, args...)
		if err != nil {
			return codeContext{}, err
		}
		for rows.Next() {
			var item codeSymbol
			if err := rows.Scan(&item.ID, &item.File, &item.Name, &item.Kind, &item.Line, &item.EndLine, &item.Signature); err != nil {
				rows.Close()
				return codeContext{}, err
			}
			out.Symbols = append(out.Symbols, item)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return codeContext{}, err
		}
	}
	// Include callers and outgoing relationships for the selected symbols.
	if ctx.Err() == nil && len(out.Symbols) > 0 {
		var placeholders []string
		args := []any{repo}
		for _, s := range out.Symbols {
			placeholders = append(placeholders, "?")
			args = append(args, s.ID)
		}
		for _, s := range out.Symbols {
			args = append(args, s.ID)
		}
		in := strings.Join(placeholders, ",")
		rows, err := db.QueryContext(ctx, `SELECT r.from_symbol,r.to_symbol,r.kind,r.file,r.line,t.from_id,COALESCE(t.to_id,''),t.resolution FROM relations r JOIN relation_targets t ON t.relation_id=r.id WHERE r.repo=? AND (t.from_id IN (`+in+`) OR t.to_id IN (`+in+`)) ORDER BY r.kind='reference',r.file,r.line,r.id LIMIT 50`, args...)
		if err != nil {
			return codeContext{}, err
		}
		defer rows.Close()
		for rows.Next() {
			var item codeRelation
			if err := rows.Scan(&item.From, &item.To, &item.Kind, &item.File, &item.Line, &item.FromID, &item.ToID, &item.Resolution); err != nil {
				return codeContext{}, err
			}
			out.Relations = append(out.Relations, item)
		}
		if err := rows.Err(); err != nil {
			return codeContext{}, err
		}
	}
	// Lookups above use stored IDs; the protocol shows them unscoped.
	publicSymbols(out.Symbols)
	for i := range out.Relations {
		out.Relations[i].FromID, out.Relations[i].ToID = graph.UnscopedID(out.Relations[i].FromID), graph.UnscopedID(out.Relations[i].ToID)
	}
	out.Status = "ready"
	return out, nil
}

func contextCmd() *cobra.Command {
	var path, query string
	var limit int
	var semantic bool
	cmd := &cobra.Command{Use: "context", Short: "Read bounded code context as protocol-1 JSON", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Second)
		defer cancel()
		out, err := codeContextFor(ctx, dbPath, repoPath, path, query, limit, semantic)
		if err != nil {
			return err
		}
		return json.NewEncoder(cmd.OutOrStdout()).Encode(out)
	}}
	cmd.Flags().StringVar(&path, "path", "", "repository-relative file")
	cmd.Flags().StringVar(&query, "query", "", "symbol words (FTS MATCH, combinable with --path and --semantic)")
	cmd.Flags().IntVar(&limit, "limit", 20, "maximum symbols (1-50)")
	cmd.Flags().BoolVar(&semantic, "semantic", false, "rank symbols by local embedding similarity")
	return cmd
}
