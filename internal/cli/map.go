package cli

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/UseTrace-SI/trace-graph/internal/graph"
	"github.com/spf13/cobra"
)

// mapSymbol is one entry of the token-budgeted repository map.
type mapSymbol struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
	Line int    `json:"line"`
}

// mapFile is one file section of the repository map. Score is the summed
// importance of its symbols; files are included in descending score order
// until the token budget is spent.
type mapFile struct {
	File    string      `json:"file"`
	Symbols []mapSymbol `json:"symbols"`
	Score   int         `json:"score"`
}

// repoMap is the protocol-1 JSON form of map and graph_map.
type repoMap struct {
	Protocol       int       `json:"protocol"`
	Repo           string    `json:"repo"`
	Tokens         int       `json:"tokens"`
	UsedTokens     int       `json:"used_tokens"`
	Files          []mapFile `json:"files"`
	Symbols        int       `json:"symbols"`
	OmittedFiles   int       `json:"omitted_files"`
	OmittedSymbols int       `json:"omitted_symbols"`
	Truncated      bool      `json:"truncated"`
	Text           string    `json:"map"`
	// Freshness is reported by the MCP server only.
	Freshness *graph.Freshness `json:"freshness,omitempty"`
}

// estimateTokens approximates a model token count as four bytes per token,
// rounded up. It is deterministic; the budget is enforced against this
// estimate, not a model tokenizer.
func estimateTokens(text string) int {
	return estimateTokensLen(len(text))
}

func estimateTokensLen(bytes int) int {
	return (bytes + 3) / 4
}

func mapCmd() *cobra.Command {
	var tokens int
	var asJSON bool
	cmd := &cobra.Command{Use: "map", Short: "Print a token-budgeted repository map", Long: `Print a compact map of the repository that fits a token budget.

Symbols are ranked by resolved call-graph importance (inbound callers weigh
most, then outbound callees); files are ranked by the summed importance of
their symbols. Lines are added until the next one would exceed --tokens.
The report counts omitted files and symbols, and truncated is true whenever
something was left out.

The token estimate is four bytes per token, not a model tokenizer.`, Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if tokens < 1 || tokens > 100000 {
			return fmt.Errorf("tokens must be 1-100000")
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Second)
		defer cancel()
		db, err := readIndex(ctx)
		if err != nil {
			return err
		}
		defer db.Close()
		if err := requireRepoState(ctx, db, repoPath); err != nil {
			return err
		}
		out, err := repoMapFor(ctx, db, repoPath, tokens)
		if err != nil {
			return err
		}
		if asJSON {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(out)
		}
		_, err = fmt.Fprint(cmd.OutOrStdout(), out.Text)
		return err
	}}
	cmd.Flags().IntVar(&tokens, "tokens", 1024, "token budget (1-100000)")
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit protocol-1 JSON with the map text and omission counts")
	return cmd
}

// symbolImportance is a symbol's resolved call-graph degree: inbound callers
// weigh three, outbound callees one.
type symbolImportance struct {
	callers int
	callees int
}

func (s symbolImportance) score() int { return 3*s.callers + s.callees }

// mapEntry is a symbol plus the ID used to look up its importance.
type mapEntry struct {
	id   string
	sym  mapSymbol
	rank int
}

// repoMapFor builds a ranked, token-budgeted map from the index. The budget
// is enforced line by line against estimateTokens, so Text never exceeds
// tokens*4 bytes; when not even the first file header fits, Text is empty.
func repoMapFor(ctx context.Context, db *sql.DB, repo string, tokens int) (repoMap, error) {
	out := repoMap{Protocol: 1, Repo: repo, Tokens: tokens, Files: []mapFile{}}
	if tokens < 1 {
		return out, fmt.Errorf("tokens must be at least 1")
	}
	importance := map[string]*symbolImportance{}
	countEdges := func(query string, inbound bool) error {
		rows, err := db.QueryContext(ctx, query, repo)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
			var id string
			var n int
			if err := rows.Scan(&id, &n); err != nil {
				return err
			}
			if importance[id] == nil {
				importance[id] = &symbolImportance{}
			}
			if inbound {
				importance[id].callers = n
			} else {
				importance[id].callees = n
			}
		}
		return rows.Err()
	}
	if err := countEdges(`SELECT t.to_id, COUNT(DISTINCT t.from_id) FROM relation_targets t JOIN relations r ON r.id=t.relation_id WHERE r.repo=? AND r.kind IN ('call','dispatch') AND t.to_id IS NOT NULL GROUP BY t.to_id`, true); err != nil {
		return out, err
	}
	if err := countEdges(`SELECT t.from_id, COUNT(DISTINCT t.to_id) FROM relation_targets t JOIN relations r ON r.id=t.relation_id WHERE r.repo=? AND r.kind IN ('call','dispatch') AND t.to_id IS NOT NULL GROUP BY t.from_id`, false); err != nil {
		return out, err
	}

	rows, err := db.QueryContext(ctx, "SELECT id,file,name,kind,line FROM symbols WHERE repo=? ORDER BY file,line,id", repo)
	if err != nil {
		return out, err
	}
	byFile := map[string][]mapEntry{}
	allSymbols := 0
	for rows.Next() {
		var e mapEntry
		var file string
		if err := rows.Scan(&e.id, &file, &e.sym.Name, &e.sym.Kind, &e.sym.Line); err != nil {
			rows.Close()
			return out, err
		}
		if imp := importance[e.id]; imp != nil {
			e.rank = imp.score()
		}
		byFile[file] = append(byFile[file], e)
		allSymbols++
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return out, err
	}
	rows.Close()

	// Rank symbols inside a file and score the file by their sum.
	type rankedFile struct {
		file  string
		score int
	}
	files := make([]rankedFile, 0, len(byFile))
	for file, entries := range byFile {
		sort.Slice(entries, func(i, j int) bool {
			if entries[i].rank != entries[j].rank {
				return entries[i].rank > entries[j].rank
			}
			return entries[i].sym.Line < entries[j].sym.Line
		})
		byFile[file] = entries
		score := 0
		for _, e := range entries {
			score += e.rank
		}
		files = append(files, rankedFile{file: file, score: score})
	}
	sort.Slice(files, func(i, j int) bool {
		if files[i].score != files[j].score {
			return files[i].score > files[j].score
		}
		return files[i].file < files[j].file
	})

	var b strings.Builder
	for _, f := range files {
		entries := byFile[f.file]
		header := f.file + ":\n"
		if len(entries) == 0 || estimateTokensLen(b.Len()+len(header)) > tokens {
			out.OmittedFiles++
			out.OmittedSymbols += len(entries)
			continue
		}
		var sec strings.Builder
		sec.WriteString(header)
		section := mapFile{File: f.file, Symbols: []mapSymbol{}, Score: f.score}
		for _, e := range entries {
			line := fmt.Sprintf("  %s %s\n", e.sym.Kind, e.sym.Name)
			if estimateTokensLen(b.Len()+sec.Len()+len(line)) > tokens {
				out.OmittedSymbols++
				continue
			}
			sec.WriteString(line)
			section.Symbols = append(section.Symbols, e.sym)
		}
		if len(section.Symbols) > 0 {
			b.WriteString(sec.String())
			out.Files = append(out.Files, section)
			out.Symbols += len(section.Symbols)
		} else {
			out.OmittedFiles++
		}
	}
	out.Text = b.String()
	out.UsedTokens = estimateTokens(out.Text)
	out.Truncated = out.OmittedFiles > 0 || out.OmittedSymbols > 0 || out.Symbols < allSymbols
	return out, nil
}
