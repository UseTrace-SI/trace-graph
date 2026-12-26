package cli

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"go/token"
	"io"
	"path"
	"path/filepath"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/UseTrace-SI/trace-graph/internal/graph"
	"github.com/spf13/cobra"
)

func requireRepoState(ctx context.Context, db *sql.DB, repo string) error {
	var indexed int64
	if err := db.QueryRowContext(ctx, "SELECT indexed_at FROM repo_state WHERE repo=?", repo).Scan(&indexed); err != nil {
		return fmt.Errorf("index unavailable; run trace-graph refresh: %w", err)
	}
	return nil
}

type inspectHunk struct {
	File     string       `json:"file"`
	OldStart int          `json:"old_start"`
	OldLines int          `json:"old_lines"`
	NewStart int          `json:"new_start"`
	NewLines int          `json:"new_lines"`
	Symbols  []codeSymbol `json:"symbols"`
}

type inspectChangesReport struct {
	Protocol int           `json:"protocol"`
	Repo     string        `json:"repo"`
	Hunks    []inspectHunk `json:"hunks"`
}

type tracePathReport struct {
	Protocol int          `json:"protocol"`
	Repo     string       `json:"repo"`
	Path     []codeSymbol `json:"path"`
}

type deadCodeReport struct {
	Protocol int          `json:"protocol"`
	Repo     string       `json:"repo"`
	Symbols  []deadSymbol `json:"symbols"`
	// LowConfidenceOmitted counts low-confidence results left out without --all.
	LowConfidenceOmitted int `json:"low_confidence_omitted"`
}

type boundaryInfo struct {
	Name    string `json:"name"`
	Symbols int    `json:"symbols"`
}

type crossBoundaryCall struct {
	From         string `json:"from_symbol"`
	To           string `json:"to_symbol"`
	FromBoundary string `json:"from_boundary"`
	ToBoundary   string `json:"to_boundary"`
	File         string `json:"file"`
	Line         int    `json:"line"`
}

type boundariesReport struct {
	Protocol           int                 `json:"protocol"`
	Repo               string              `json:"repo"`
	Boundaries         []boundaryInfo      `json:"boundaries"`
	CrossBoundaryCalls []crossBoundaryCall `json:"cross_boundary_calls"`
	Truncated          bool                `json:"truncated,omitempty"`
}

func inspectCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "inspect", Short: "Inspect repository changes, paths, dead code, boundaries and complexity"}
	cmd.AddCommand(inspectChangesCmd())
	cmd.AddCommand(inspectTracePathCmd())
	cmd.AddCommand(inspectDeadCodeCmd())
	cmd.AddCommand(inspectBoundariesCmd())
	cmd.AddCommand(inspectComplexityCmd())
	return cmd
}

// ---------- inspect changes ----------

func inspectChangesCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{Use: "changes", Short: "Map git diff hunks to symbols in the graph", RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Second)
		defer cancel()
		diff, err := runGitDiff(ctx, repoPath)
		if err != nil {
			return err
		}
		hunks := parseGitDiff(diff)

		db, err := readIndex(ctx)
		if err != nil {
			return err
		}
		defer db.Close()
		if err := requireRepoState(ctx, db, repoPath); err != nil {
			return err
		}

		// Load symbols with end lines.
		rows, err := db.QueryContext(ctx, `SELECT s.id,s.file,s.name,s.kind,s.line,COALESCE(c.end_line,0),substr(COALESCE(s.signature,''),1,2048) FROM symbols s LEFT JOIN symbol_content c ON c.symbol_id=s.id WHERE s.repo=? ORDER BY s.file,s.line,s.id`, repoPath)
		if err != nil {
			return err
		}
		byFile := map[string][]codeSymbol{}
		for rows.Next() {
			var s codeSymbol
			if err := rows.Scan(&s.ID, &s.File, &s.Name, &s.Kind, &s.Line, &s.EndLine, &s.Signature); err != nil {
				rows.Close()
				return err
			}
			byFile[s.File] = append(byFile[s.File], s)
		}
		err = rows.Err()
		rows.Close()
		if err != nil {
			return err
		}

		mapper := gitPathMapper(ctx, repoPath)
		report := inspectChangesReport{Protocol: 1, Repo: repoPath, Hunks: []inspectHunk{}}
		for _, h := range hunks {
			iH := inspectHunk{OldStart: h.OldStart, OldLines: h.OldLines, NewStart: h.NewStart, NewLines: h.NewLines}
			filePath := h.NewFile
			start := h.NewStart
			count := h.NewLines
			if h.NewFile == "/dev/null" {
				filePath = h.OldFile
				start = h.OldStart
				count = h.OldLines
			}
			if start < 1 {
				start = 1
			}
			end := start + count - 1
			if count <= 0 {
				end = start
			}
			rel := mapper(filePath)
			if rel != "" {
				iH.File = rel
				seen := map[string]bool{}
				for _, sym := range byFile[rel] {
					symEnd := sym.EndLine
					if symEnd < sym.Line {
						symEnd = sym.Line
					}
					if sym.Line <= end && symEnd >= start {
						if seen[sym.ID] {
							continue
						}
						seen[sym.ID] = true
						iH.Symbols = append(iH.Symbols, sym)
					}
				}
				publicSymbols(iH.Symbols)
			} else {
				iH.File = filePath
			}
			if iH.Symbols == nil {
				iH.Symbols = []codeSymbol{}
			}
			report.Hunks = append(report.Hunks, iH)
		}

		if asJSON {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(report)
		}
		for _, h := range report.Hunks {
			endLine := h.NewStart + h.NewLines - 1
			if h.NewLines <= 0 {
				endLine = h.NewStart
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s  lines %d-%d\n", h.File, h.NewStart, endLine)
			for _, s := range h.Symbols {
				fmt.Fprintf(cmd.OutOrStdout(), "  %s:%d  %s  %s\n", s.File, s.Line, s.Kind, s.Name)
			}
			if len(h.Symbols) == 0 {
				fmt.Fprintln(cmd.OutOrStdout(), "  (no symbols)")
			}
		}
		if len(report.Hunks) == 0 {
			fmt.Fprintln(cmd.OutOrStdout(), "no changes")
		}
		return nil
	}}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit JSON")
	return cmd
}

type diffHunk struct {
	OldFile  string
	NewFile  string
	OldStart int
	OldLines int
	NewStart int
	NewLines int
}

func runGitDiff(ctx context.Context, repo string) (string, error) {
	const maxDiffBytes = 8 << 20 // bound memory on large or hostile repositories
	gitFlags := []string{"-c", "core.quotePath=false", "-c", "diff.noprefix=false", "-c", "diff.relative=false"}
	runDiff := func(extra ...string) (string, error) {
		args := append(append([]string{}, gitFlags...), extra...)
		cmd := graph.LocalGitCommand(ctx, repo, args...)
		pipe, err := cmd.StdoutPipe()
		if err != nil {
			return "", err
		}
		if err := cmd.Start(); err != nil {
			return "", err
		}
		raw, readErr := io.ReadAll(io.LimitReader(pipe, maxDiffBytes+1))
		if len(raw) > maxDiffBytes {
			_ = pipe.Close()
			if cmd.Process != nil {
				_ = cmd.Process.Kill()
			}
			_ = cmd.Wait()
			return "", fmt.Errorf("diff exceeds %d bytes", maxDiffBytes)
		}
		waitErr := cmd.Wait()
		if readErr != nil {
			return "", readErr
		}
		if waitErr != nil {
			return "", waitErr
		}
		return string(raw), nil
	}
	hasHEAD := graph.LocalGitCommand(ctx, repo, "rev-parse", "--verify", "-q", "HEAD").Run() == nil
	if hasHEAD {
		return runDiff("diff", "HEAD", "-U0", "--no-color", "--no-ext-diff", "--no-textconv")
	}
	// Unborn HEAD (no commits yet): diff the working tree against the empty
	// tree so both staged and unstaged changes (including intent-to-add files)
	// are captured cleanly in one pass without duplicate hunks.
	emptyCmd := graph.LocalGitCommand(ctx, repo, "hash-object", "-t", "tree", "--stdin")
	emptyCmd.Stdin = strings.NewReader("")
	if out, err := emptyCmd.Output(); err == nil {
		if emptyTree := strings.TrimSpace(string(out)); emptyTree != "" {
			return runDiff("diff", emptyTree, "-U0", "--no-color", "--no-ext-diff", "--no-textconv")
		}
	}
	cached, cachedErr := runDiff("diff", "--cached", "-U0", "--no-color", "--no-ext-diff", "--no-textconv")
	unstaged, unstagedErr := runDiff("diff", "-U0", "--no-color", "--no-ext-diff", "--no-textconv")
	if cachedErr != nil && unstagedErr != nil {
		return "", cachedErr
	}
	if len(cached)+len(unstaged) > maxDiffBytes {
		return "", fmt.Errorf("diff exceeds %d bytes", maxDiffBytes)
	}
	return cached + unstaged, nil
}

var diffHunkRe = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

func parseGitDiff(diff string) []diffHunk {
	var hunks []diffHunk
	var oldFile, newFile string
	oldRem, newRem := 0, 0
	for _, rawLine := range strings.Split(diff, "\n") {
		line := strings.TrimSuffix(rawLine, "\r")
		if oldRem > 0 || newRem > 0 {
			switch {
			case strings.HasPrefix(line, "-"):
				if oldRem > 0 {
					oldRem--
				}
				continue
			case strings.HasPrefix(line, "+"):
				if newRem > 0 {
					newRem--
				}
				continue
			case strings.HasPrefix(line, " "):
				if oldRem > 0 {
					oldRem--
				}
				if newRem > 0 {
					newRem--
				}
				continue
			case strings.HasPrefix(line, `\`):
				continue
			default:
				// Reset on unexpected/truncated hunk body so subsequent file
				// headers still parse cleanly.
				oldRem, newRem = 0, 0
			}
		}
		if strings.HasPrefix(line, "diff --git ") {
			oldFile, newFile = "", ""
			oldRem, newRem = 0, 0
		} else if strings.HasPrefix(line, "--- ") {
			p := strings.TrimPrefix(line, "--- ")
			if i := strings.IndexByte(p, '\t'); i >= 0 {
				p = p[:i]
			}
			p = strings.TrimSpace(p)
			if p == "/dev/null" {
				oldFile = "/dev/null"
			} else {
				oldFile = strings.TrimPrefix(p, "a/")
			}
		} else if strings.HasPrefix(line, "+++ ") {
			p := strings.TrimPrefix(line, "+++ ")
			if i := strings.IndexByte(p, '\t'); i >= 0 {
				p = p[:i]
			}
			p = strings.TrimSpace(p)
			if p == "/dev/null" {
				newFile = "/dev/null"
			} else {
				newFile = strings.TrimPrefix(p, "b/")
			}
		} else if m := diffHunkRe.FindStringSubmatch(line); m != nil {
			oldStart := atoiSafe(m[1])
			oldCount := 1
			if m[2] != "" {
				oldCount = atoiSafe(m[2])
			}
			newStart := atoiSafe(m[3])
			newCount := 1
			if m[4] != "" {
				newCount = atoiSafe(m[4])
			}
			oldRem, newRem = oldCount, newCount
			hunks = append(hunks, diffHunk{
				OldFile: oldFile, NewFile: newFile,
				OldStart: oldStart, OldLines: oldCount,
				NewStart: newStart, NewLines: newCount,
			})
		}
	}
	return hunks
}

func atoiSafe(s string) int {
	n, _ := strconv.Atoi(strings.TrimSpace(s))
	return n
}

func gitPathMapper(ctx context.Context, repo string) func(string) string {
	cmd := graph.LocalGitCommand(ctx, repo, "rev-parse", "--show-toplevel", "--show-prefix")
	out, err := cmd.Output()
	if err != nil {
		return func(p string) string { return filepath.ToSlash(strings.TrimPrefix(strings.TrimPrefix(p, "a/"), "b/")) }
	}
	lines := strings.Split(strings.TrimSuffix(strings.ReplaceAll(string(out), "\r\n", "\n"), "\n"), "\n")
	prefix := ""
	if len(lines) > 1 {
		prefix = filepath.ToSlash(lines[1])
	}
	return func(gitPath string) string {
		gitPath = filepath.ToSlash(gitPath)
		rel, under := strings.CutPrefix(gitPath, prefix)
		if !under || rel == "" {
			return ""
		}
		return rel
	}
}

// ---------- inspect trace-path ----------

func inspectTracePathCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{Use: "trace-path <caller> <callee>", Short: "Shortest path between two symbols through the call graph", Args: cobra.ExactArgs(2), RunE: func(cmd *cobra.Command, args []string) error {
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

		start, err := resolveSymbol(ctx, db, repoPath, args[0])
		if err != nil {
			return err
		}
		end, err := resolveSymbol(ctx, db, repoPath, args[1])
		if err != nil {
			return err
		}

		// Load symbols.
		symRows, err := db.QueryContext(ctx, "SELECT s.id,s.file,s.name,s.kind,s.line,COALESCE(sc.end_line,0),substr(COALESCE(s.signature,''),1,2048) FROM symbols s LEFT JOIN symbol_content sc ON sc.symbol_id=s.id WHERE s.repo=?", repoPath)
		if err != nil {
			return err
		}
		symbols := map[string]codeSymbol{}
		for symRows.Next() {
			var s codeSymbol
			if err := symRows.Scan(&s.ID, &s.File, &s.Name, &s.Kind, &s.Line, &s.EndLine, &s.Signature); err != nil {
				symRows.Close()
				return err
			}
			symbols[s.ID] = s
		}
		if err := symRows.Err(); err != nil {
			symRows.Close()
			return err
		}
		symRows.Close()

		// Directed adjacency over call edges.
		adjSet := map[string]map[string]bool{}
		relRows, err := db.QueryContext(ctx, `SELECT t.from_id, t.to_id FROM relation_targets t JOIN relations r ON r.id=t.relation_id WHERE r.repo=? AND r.kind='call' AND t.to_id IS NOT NULL`, repoPath)
		if err != nil {
			return err
		}
		for relRows.Next() {
			var from, to string
			if err := relRows.Scan(&from, &to); err != nil {
				relRows.Close()
				return err
			}
			if adjSet[from] == nil {
				adjSet[from] = map[string]bool{}
			}
			adjSet[from][to] = true
		}
		if err := relRows.Err(); err != nil {
			relRows.Close()
			return err
		}
		relRows.Close()
		adj := make(map[string][]string, len(adjSet))
		for from, tos := range adjSet {
			list := make([]string, 0, len(tos))
			for to := range tos {
				list = append(list, to)
			}
			sort.Strings(list)
			adj[from] = list
		}

		// BFS.
		parent := map[string]string{start.ID: ""}
		queue := []string{start.ID}
		found := start.ID == end.ID
		for len(queue) > 0 && !found {
			if err := ctx.Err(); err != nil {
				return err
			}
			cur := queue[0]
			queue = queue[1:]
			for _, nxt := range adj[cur] {
				if _, ok := parent[nxt]; ok {
					continue
				}
				parent[nxt] = cur
				if nxt == end.ID {
					found = true
					break
				}
				queue = append(queue, nxt)
			}
		}
		if !found {
			// maybe same symbol already? handle
			if start.ID != end.ID {
				return fmt.Errorf("no path between symbols")
			}
		}

		// Reconstruct from end to start, then reverse in O(L).
		var pathIDs []string
		for cur := end.ID; cur != ""; {
			pathIDs = append(pathIDs, cur)
			if cur == start.ID {
				break
			}
			cur = parent[cur]
		}
		for i, j := 0, len(pathIDs)-1; i < j; i, j = i+1, j-1 {
			pathIDs[i], pathIDs[j] = pathIDs[j], pathIDs[i]
		}
		if len(pathIDs) == 0 || pathIDs[0] != start.ID {
			// fallback single
			pathIDs = []string{start.ID}
		}

		pathSymbols := []codeSymbol{}
		for _, id := range pathIDs {
			if s, ok := symbols[id]; ok {
				pathSymbols = append(pathSymbols, s)
			}
		}
		publicSymbols(pathSymbols)

		report := tracePathReport{Protocol: 1, Repo: repoPath, Path: pathSymbols}
		if report.Path == nil {
			report.Path = []codeSymbol{}
		}

		if asJSON {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(report)
		}
		names := []string{}
		for _, s := range pathSymbols {
			names = append(names, s.Name)
		}
		fmt.Fprintln(cmd.OutOrStdout(), strings.Join(names, " -> "))
		for _, s := range pathSymbols {
			fmt.Fprintf(cmd.OutOrStdout(), "  %s:%d  %s  %s\n", s.File, s.Line, s.Kind, s.Name)
		}
		return nil
	}}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit JSON")
	return cmd
}

func resolveSymbol(ctx context.Context, db *sql.DB, repo, selector string) (codeSymbol, error) {
	scoped := graph.ScopedID(repo, selector)
	rows, err := db.QueryContext(ctx, "SELECT s.id,s.file,s.name,s.kind,s.line,COALESCE(sc.end_line,0),substr(COALESCE(s.signature,''),1,2048) FROM symbols s LEFT JOIN symbol_content sc ON sc.symbol_id=s.id WHERE (s.name=? OR s.id IN (?,?)) AND s.repo=? ORDER BY s.file,s.line,s.id LIMIT 2", selector, selector, scoped, repo)
	if err != nil {
		return codeSymbol{}, err
	}
	var roots []codeSymbol
	for rows.Next() {
		var s codeSymbol
		if err := rows.Scan(&s.ID, &s.File, &s.Name, &s.Kind, &s.Line, &s.EndLine, &s.Signature); err != nil {
			rows.Close()
			return codeSymbol{}, err
		}
		roots = append(roots, s)
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return codeSymbol{}, err
	}
	if len(roots) == 0 {
		return codeSymbol{}, fmt.Errorf("symbol not found: %s", selector)
	}
	if len(roots) > 1 {
		return codeSymbol{}, fmt.Errorf("ambiguous symbol; use the symbol ID from context")
	}
	return roots[0], nil
}

// ---------- inspect dead-code ----------

// deadSymbol is a function or method nothing in the index calls, dispatches
// to, references as a value or registers as a route handler.
type deadSymbol struct {
	codeSymbol
	// Confidence is high when the index resolves every way the symbol
	// could be used, and low when it may be used in ways the index does
	// not see (interfaces outside the module, reflection, unresolved
	// dynamic calls); Reason says which.
	Confidence string `json:"confidence"`
	Reason     string `json:"reason,omitempty"`
}

func inspectDeadCodeCmd() *cobra.Command {
	var asJSON, all bool
	var exclude []string
	cmd := &cobra.Command{Use: "dead-code", Short: "List functions and methods with no callers or references", Long: `List functions and methods that nothing in the index calls, dispatches to,
references as a value (callbacks, handlers, method values) or registers as
a route handler.

Entry points and tests (main, init, Test*, Benchmark*, Example*, Fuzz*,
test files), exported Go functions of importable packages (their callers
can live in other modules), cgo exports and //go:linkname targets are
never reported, nor are languages whose calls this build does not record.

Each result has a confidence: high when the index resolves every way the
symbol could be used, low otherwise (for example an exported method that
may satisfy an interface from a dependency). Only high-confidence results
are listed unless --all is given.

--exclude skips results whose file matches a glob (path.Match syntax) or a
directory prefix; repeat it for several patterns.`, Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if err := validateExcludePatterns(exclude); err != nil {
			return err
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
		report, err := deadCode(ctx, db, repoPath, all, exclude)
		if err != nil {
			return err
		}
		if asJSON {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(report)
		}
		for _, s := range report.Symbols {
			if s.Confidence == "low" {
				fmt.Fprintf(cmd.OutOrStdout(), "%s:%d  %s  %s  (low confidence: %s)\n", s.File, s.Line, s.Kind, s.Name, s.Reason)
				continue
			}
			fmt.Fprintf(cmd.OutOrStdout(), "%s:%d  %s  %s\n", s.File, s.Line, s.Kind, s.Name)
		}
		if len(report.Symbols) == 0 {
			fmt.Fprintln(cmd.OutOrStdout(), "no dead code")
		}
		if report.LowConfidenceOmitted > 0 {
			fmt.Fprintf(cmd.OutOrStdout(), "%d low-confidence result(s) omitted; use --all to list them\n", report.LowConfidenceOmitted)
		}
		return nil
	}}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit JSON")
	cmd.Flags().BoolVar(&all, "all", false, "also list low-confidence results")
	cmd.Flags().StringArrayVar(&exclude, "exclude", nil, "skip files matching a glob or directory prefix (repeatable)")
	return cmd
}

// validateExcludePatterns checks that every non-empty pattern is a valid
// path.Match glob so malformed patterns fail clearly instead of being ignored.
func validateExcludePatterns(patterns []string) error {
	for _, pattern := range patterns {
		pattern = strings.TrimSpace(pattern)
		if pattern == "" {
			continue
		}
		if _, err := path.Match(pattern, ""); err != nil {
			return fmt.Errorf("invalid exclude pattern %q: %w", pattern, err)
		}
	}
	return nil
}

// excludedPath reports whether a repository-relative file matches one of the
// exclusion patterns. A pattern is a path.Match glob, a plain path, or a
// directory prefix when it ends in "/" (or matches a leading directory).
func excludedPath(file string, patterns []string) bool {
	for _, pattern := range patterns {
		pattern = strings.TrimSpace(pattern)
		if pattern == "" {
			continue
		}
		if matched, err := path.Match(pattern, file); err == nil && matched {
			return true
		}
		prefix := strings.TrimSuffix(pattern, "/")
		if file == prefix || strings.HasPrefix(file, prefix+"/") {
			return true
		}
	}
	return false
}

func deadCode(ctx context.Context, db *sql.DB, repo string, all bool, exclude []string) (deadCodeReport, error) {
	report := deadCodeReport{Protocol: 1, Repo: repo, Symbols: []deadSymbol{}}
	if err := validateExcludePatterns(exclude); err != nil {
		return report, err
	}
	incoming := map[string]bool{}
	rows, err := db.QueryContext(ctx, `SELECT t.to_id FROM relation_targets t JOIN relations r ON r.id=t.relation_id WHERE r.repo=? AND r.kind IN ('call','dispatch','reference','route') AND t.to_id IS NOT NULL`, repo)
	if err != nil {
		return report, err
	}
	for rows.Next() {
		var id string
		if err := rows.Scan(&id); err != nil {
			rows.Close()
			return report, err
		}
		incoming[id] = true
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return report, err
	}
	goTypes, err := loadGoEvidence(ctx, db, repo)
	if err != nil {
		return report, err
	}
	symRows, err := db.QueryContext(ctx, "SELECT s.id,s.file,s.name,s.kind,s.line,COALESCE(sc.end_line,0),substr(COALESCE(s.signature,''),1,2048),COALESCE(scope.namespace,''),COALESCE(receiver.receiver,'') FROM symbols s LEFT JOIN symbol_content sc ON sc.symbol_id=s.id LEFT JOIN symbol_scopes scope ON scope.symbol_id=s.id LEFT JOIN symbol_receivers receiver ON receiver.symbol_id=s.id WHERE s.repo=? AND s.kind IN ('func','method') ORDER BY s.file,s.line,s.id", repo)
	if err != nil {
		return report, err
	}
	type candidate struct {
		codeSymbol
		namespace, key string
	}
	var candidates []candidate
	// Declarations of one name in several files of a package are build
	// variants (foo_linux.go, foo_other.go): calls resolve to none of them.
	declarations := map[string]int{}
	for symRows.Next() {
		var c candidate
		var receiver string
		if err := symRows.Scan(&c.ID, &c.File, &c.Name, &c.Kind, &c.Line, &c.EndLine, &c.Signature, &c.namespace, &receiver); err != nil {
			symRows.Close()
			return report, err
		}
		c.key = c.namespace + "\x00" + c.Kind + "\x00" + receiver + "\x00" + c.Name
		declarations[c.key]++
		if !incoming[c.ID] && !isEntryPointOrTest(c.codeSymbol) && !excludedPath(c.File, exclude) {
			candidates = append(candidates, c)
		}
	}
	err = symRows.Err()
	symRows.Close()
	if err != nil {
		return report, err
	}
	for _, c := range candidates {
		confidence, reason, listed := deadCodeConfidence(c.codeSymbol, c.namespace, goTypes)
		if !listed {
			continue
		}
		if confidence == "high" && declarations[c.key] > 1 {
			confidence, reason = "low", "declared in several files of its package (build variants), so calls resolve to none of them"
		}
		if confidence == "high" {
			if use := goTypes.uses[goPackageName{path.Dir(c.File), c.Kind, c.Name}]; use != "" {
				confidence, reason = "low", use
			} else if goTypes.unparsedUse(c.codeSymbol) {
				confidence, reason = "low", "a Go file with a syntax error names it, so its calls are not known"
			}
		}
		if confidence == "low" && !all {
			report.LowConfidenceOmitted++
			continue
		}
		report.Symbols = append(report.Symbols, deadSymbol{codeSymbol: c.codeSymbol, Confidence: confidence, Reason: reason})
	}
	for i := range report.Symbols {
		report.Symbols[i].ID = graph.UnscopedID(report.Symbols[i].ID)
	}
	return report, nil
}

// goEvidence is what the index could not find out about uses of Go code.
type goEvidence struct {
	// partial says why the type pass did not see every package.
	partial   string
	workspace bool
	skipped   int               // Go files outside the pass, such as other platforms'
	modules   map[string]string // see graph's go.mod handling: "" does not resolve
	// uses are the names of a package that may be used in a way that has no
	// known target, with the reason.
	uses map[goPackageName]string
	// unparsed are the names used in files with a syntax error: by directory,
	// and in any directory under "".
	unparsed map[goPackageName]bool
}

// unparsedUse reports whether a file with a syntax error may use a function
// or method: one of its package, or any file if it is exported.
func (e goEvidence) unparsedUse(s codeSymbol) bool {
	return e.unparsed[goPackageName{dir: path.Dir(s.File), name: s.Name}] ||
		token.IsExported(s.Name) && e.unparsed[goPackageName{name: s.Name}]
}

type goPackageName struct{ dir, kind, name string }

func loadGoEvidence(ctx context.Context, db *sql.DB, repo string) (goEvidence, error) {
	evidence := goEvidence{uses: map[goPackageName]string{}, unparsed: map[goPackageName]bool{}}
	var complete int
	var detail string
	switch err := db.QueryRowContext(ctx, "SELECT complete,detail FROM repo_resolution WHERE repo=?", repo).Scan(&complete, &detail); err {
	case nil:
		var stats struct {
			Status    string            `json:"status"`
			Skipped   int               `json:"skipped_files"`
			Workspace bool              `json:"workspace"`
			Modules   map[string]string `json:"modules"`
		}
		if err := json.Unmarshal([]byte(detail), &stats); err != nil {
			return evidence, fmt.Errorf("reading the Go type pass record: %w", err)
		}
		evidence.workspace = stats.Workspace
		evidence.skipped, evidence.modules = stats.Skipped, stats.Modules
		// A skipped pass is recorded as complete: repeating it changes nothing.
		if stats.Status == "skipped" {
			evidence.partial = "Go type checking was skipped for this index"
		} else if complete != 1 {
			evidence.partial = "Go type checking was partial for this index"
		}
	case sql.ErrNoRows:
	default:
		return evidence, err
	}
	rows, err := db.QueryContext(ctx, `SELECT DISTINCT r.file,r.to_symbol,r.kind,t.hint FROM relation_targets t JOIN relations r ON r.id=t.relation_id
		WHERE r.repo=? AND r.kind IN ('call','reference') AND t.to_id IS NULL AND t.resolution='unresolved' AND r.file LIKE '%.go'`, repo)
	if err != nil {
		return evidence, err
	}
	defer rows.Close()
	for rows.Next() {
		var file, name, kind, hint string
		if err := rows.Scan(&file, &name, &kind, &hint); err != nil {
			return evidence, err
		}
		if hint == graph.GoUnparsedHint {
			evidence.unparsed[goPackageName{dir: path.Dir(file), name: name}] = true
			evidence.unparsed[goPackageName{name: name}] = true
			continue
		}
		key, reason := goPackageName{path.Dir(file), "method", name}, "a "+kind+" of this name in its package has no known target"
		switch hint {
		case graph.GoInterfaceMethodHint:
			reason = "an interface of its package declares this method"
		case "identifier":
			key.kind = "func"
		}
		if evidence.uses[key] == "" || hint == graph.GoInterfaceMethodHint {
			evidence.uses[key] = reason
		}
	}
	return evidence, rows.Err()
}

// importGap reports gaps in workspace coverage or evidence from importers.
func (e goEvidence) importGap(file string, importable bool) string {
	if !e.workspace && !importable {
		return ""
	}
	for dir := path.Dir(file); ; dir = path.Dir(dir) {
		module, found := e.modules[dir]
		if !found && dir != "." {
			continue
		}
		switch {
		case e.workspace && module == "":
			return "its package has no unique module in the active Go workspace, so type checking skips it"
		case module == "":
			return "no unique module path is known for its package, so imports of it are not resolved"
		case !importable || e.skipped == 0:
			return ""
		case e.workspace:
			return "files outside the Go type check may call it through a workspace import"
		case dir != ".":
			return "Go files left out of type checking may use it: imports of a nested module are resolved by types only"
		default:
			return ""
		}
	}
}

// deadCodeConfidence classifies an uncalled function or method; listed is
// false for symbols the index cannot judge at all and for public API.
func deadCodeConfidence(s codeSymbol, namespace string, goTypes goEvidence) (confidence, reason string, listed bool) {
	lang, ok := graph.FileLanguage(s.File)
	if !ok || !lang.Calls {
		return "", "", false // calls of this language are not recorded
	}
	switch lang.CallTargets {
	case "none":
		return "low", "this build does not resolve call targets", true
	case "lexical":
		return "low", "lexical call resolution does not see dynamic or framework calls", true
	}
	pkg := namespace
	if i := strings.LastIndex(namespace, "|"); i >= 0 {
		pkg = namespace[i+1:]
	}
	exported := token.IsExported(s.Name)
	internal := strings.HasPrefix(s.File, "internal/") || strings.Contains(s.File, "/internal/")
	switch {
	case exported && s.Kind == "func" && pkg != "main" && !internal:
		return "", "", false // public API of an importable package
	case exported && s.Kind == "method":
		return "low", "an exported method may satisfy an interface outside the module or be called by reflection", true
	case goTypes.partial != "":
		return "low", goTypes.partial, true
	}
	if gap := goTypes.importGap(s.File, exported && pkg != "main"); gap != "" {
		return "low", gap, true
	}
	return "high", "", true
}

func isEntryPointOrTest(s codeSymbol) bool {
	name := s.Name
	if name == "main" || name == "init" {
		return true
	}
	if strings.HasPrefix(name, "Test") || strings.HasPrefix(name, "Benchmark") || strings.HasPrefix(name, "Example") || strings.HasPrefix(name, "Fuzz") || strings.HasPrefix(name, "test_") {
		return true
	}
	if strings.Contains(s.File, "_test.") || strings.Contains(s.File, ".test.") || strings.Contains(s.File, ".spec.") {
		return true
	}
	if strings.Contains(s.File, "/testdata/") {
		return true
	}
	return false
}

// ---------- inspect boundaries ----------

func inspectBoundariesCmd() *cobra.Command {
	var asJSON bool
	cmd := &cobra.Command{Use: "boundaries", Short: "List module/package boundaries and cross-boundary calls", RunE: func(cmd *cobra.Command, _ []string) error {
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
		report, err := boundaries(ctx, db, repoPath, 0)
		if err != nil {
			return err
		}
		if asJSON {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(report)
		}
		fmt.Fprintln(cmd.OutOrStdout(), "boundaries:")
		for _, b := range report.Boundaries {
			fmt.Fprintf(cmd.OutOrStdout(), "  %s  (%d symbols)\n", b.Name, b.Symbols)
		}
		fmt.Fprintln(cmd.OutOrStdout(), "cross-boundary calls:")
		for _, c := range report.CrossBoundaryCalls {
			fmt.Fprintf(cmd.OutOrStdout(), "  %s -> %s  [%s -> %s]  %s:%d\n", c.From, c.To, c.FromBoundary, c.ToBoundary, c.File, c.Line)
		}
		if len(report.CrossBoundaryCalls) == 0 {
			fmt.Fprintln(cmd.OutOrStdout(), "  (none)")
		}
		return nil
	}}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit JSON")
	return cmd
}

// boundaries groups symbols by namespace and lists cross-namespace calls. A
// limit above zero caps each list and sets truncated; 0 is unbounded.
func boundaries(ctx context.Context, db *sql.DB, repo string, limit int) (boundariesReport, error) {
	report := boundariesReport{Protocol: 1, Repo: repo, Boundaries: []boundaryInfo{}, CrossBoundaryCalls: []crossBoundaryCall{}}
	// namespace per symbol
	nsMap := map[string]string{}
	nsRows, err := db.QueryContext(ctx, "SELECT symbol_id, namespace FROM symbol_scopes WHERE repo=?", repo)
	if err != nil {
		return report, err
	}
	for nsRows.Next() {
		var id, ns string
		if err := nsRows.Scan(&id, &ns); err != nil {
			nsRows.Close()
			return report, err
		}
		nsMap[id] = ns
	}
	if err := nsRows.Err(); err != nil {
		nsRows.Close()
		return report, err
	}
	nsRows.Close()

	counts := map[string]int{}
	for _, ns := range nsMap {
		counts[ns]++
	}
	for name, n := range counts {
		report.Boundaries = append(report.Boundaries, boundaryInfo{Name: name, Symbols: n})
	}
	sort.Slice(report.Boundaries, func(i, j int) bool { return report.Boundaries[i].Name < report.Boundaries[j].Name })

	// Need symbol names.
	symName := map[string]string{}
	symRows, err := db.QueryContext(ctx, "SELECT id, name FROM symbols WHERE repo=?", repo)
	if err != nil {
		return report, err
	}
	for symRows.Next() {
		var id, name string
		if err := symRows.Scan(&id, &name); err != nil {
			symRows.Close()
			return report, err
		}
		symName[id] = name
	}
	if err := symRows.Err(); err != nil {
		symRows.Close()
		return report, err
	}
	symRows.Close()

	relRows, err := db.QueryContext(ctx, `SELECT t.from_id, t.to_id, r.file, r.line FROM relation_targets t JOIN relations r ON r.id=t.relation_id WHERE r.repo=? AND r.kind='call' AND t.to_id IS NOT NULL`, repo)
	if err != nil {
		return report, err
	}
	for relRows.Next() {
		var fromID, toID, file string
		var line int
		if err := relRows.Scan(&fromID, &toID, &file, &line); err != nil {
			relRows.Close()
			return report, err
		}
		fromNS := nsMap[fromID]
		toNS := nsMap[toID]
		if fromNS == "" || toNS == "" || fromNS == toNS {
			continue
		}
		report.CrossBoundaryCalls = append(report.CrossBoundaryCalls, crossBoundaryCall{
			From:         symName[fromID],
			To:           symName[toID],
			FromBoundary: fromNS,
			ToBoundary:   toNS,
			File:         file,
			Line:         line,
		})
	}
	if err := relRows.Err(); err != nil {
		relRows.Close()
		return report, err
	}
	relRows.Close()
	sort.Slice(report.CrossBoundaryCalls, func(i, j int) bool {
		a, b := report.CrossBoundaryCalls[i], report.CrossBoundaryCalls[j]
		if a.FromBoundary != b.FromBoundary {
			return a.FromBoundary < b.FromBoundary
		}
		if a.ToBoundary != b.ToBoundary {
			return a.ToBoundary < b.ToBoundary
		}
		if a.From != b.From {
			return a.From < b.From
		}
		if a.To != b.To {
			return a.To < b.To
		}
		if a.File != b.File {
			return a.File < b.File
		}
		return a.Line < b.Line
	})
	if limit > 0 {
		if len(report.Boundaries) > limit {
			report.Boundaries, report.Truncated = report.Boundaries[:limit], true
		}
		if len(report.CrossBoundaryCalls) > limit {
			report.CrossBoundaryCalls, report.Truncated = report.CrossBoundaryCalls[:limit], true
		}
	}
	return report, nil
}

// ---------- inspect complexity ----------

// complexityMetric describes the graph-only complexity score. It is a
// heuristic: the index stores relationships, not branch counts.
const complexityMetric = "score = 1 + distinct resolved callees (call and dispatch); callers is the distinct inbound count. A heuristic from the index, not cyclomatic complexity."

type complexityEntry struct {
	codeSymbol
	Callers  int `json:"callers"`
	Callees  int `json:"callees"`
	Dispatch int `json:"dispatch"`
	Score    int `json:"score"`
}

type complexityReport struct {
	Protocol  int               `json:"protocol"`
	Repo      string            `json:"repo"`
	Metric    string            `json:"metric"`
	Symbols   []complexityEntry `json:"symbols"`
	Truncated bool              `json:"truncated"`
}

func inspectComplexityCmd() *cobra.Command {
	var asJSON bool
	var limit int
	cmd := &cobra.Command{Use: "complexity", Short: "Rank functions and methods by structural complexity", Long: `Rank functions and methods by a graph-only complexity heuristic.

score is 1 + the number of distinct resolved callees (call and dispatch
edges). callers is the number of distinct resolved inbound callers and
dispatch is the number of distinct dispatch targets. This is not
cyclomatic complexity: the index stores relationships, not branches, so
the score is a lower bound and a ranking signal, not a verdict.`, Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if limit < 1 || limit > 1000 {
			return fmt.Errorf("limit must be 1-1000")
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
		report, err := complexity(ctx, db, repoPath, limit)
		if err != nil {
			return err
		}
		if asJSON {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(report)
		}
		for _, s := range report.Symbols {
			fmt.Fprintf(cmd.OutOrStdout(), "%4d  %s:%d  %s  %s  (callers %d, callees %d, dispatch %d)\n", s.Score, s.File, s.Line, s.Kind, s.Name, s.Callers, s.Callees, s.Dispatch)
		}
		if len(report.Symbols) == 0 {
			fmt.Fprintln(cmd.OutOrStdout(), "no functions indexed")
		}
		if report.Truncated {
			fmt.Fprintln(cmd.OutOrStdout(), "Partial result: limit reached.")
		}
		return nil
	}}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit JSON")
	cmd.Flags().IntVar(&limit, "limit", 50, "maximum symbols (1-1000)")
	return cmd
}

// complexity ranks functions and methods by out-degree in the resolved call
// graph, with inbound counts for context. It reads only the index.
func complexity(ctx context.Context, db *sql.DB, repo string, limit int) (complexityReport, error) {
	report := complexityReport{Protocol: 1, Repo: repo, Metric: complexityMetric, Symbols: []complexityEntry{}}
	rows, err := db.QueryContext(ctx, `SELECT t.from_id, t.to_id, r.kind FROM relation_targets t JOIN relations r ON r.id=t.relation_id WHERE r.repo=? AND r.kind IN ('call','dispatch') AND t.to_id IS NOT NULL`, repo)
	if err != nil {
		return report, err
	}
	out := map[string]map[string]bool{}
	in := map[string]map[string]bool{}
	dispatch := map[string]map[string]bool{}
	for rows.Next() {
		var from, to, kind string
		if err := rows.Scan(&from, &to, &kind); err != nil {
			rows.Close()
			return report, err
		}
		if out[from] == nil {
			out[from] = map[string]bool{}
		}
		out[from][to] = true
		if in[to] == nil {
			in[to] = map[string]bool{}
		}
		in[to][from] = true
		if kind == "dispatch" {
			if dispatch[from] == nil {
				dispatch[from] = map[string]bool{}
			}
			dispatch[from][to] = true
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return report, err
	}
	rows.Close()

	symRows, err := db.QueryContext(ctx, "SELECT s.id,s.file,s.name,s.kind,s.line,COALESCE(sc.end_line,0),substr(COALESCE(s.signature,''),1,2048) FROM symbols s LEFT JOIN symbol_content sc ON sc.symbol_id=s.id WHERE s.repo=? AND s.kind IN ('func','method')", repo)
	if err != nil {
		return report, err
	}
	for symRows.Next() {
		var s complexityEntry
		if err := symRows.Scan(&s.ID, &s.File, &s.Name, &s.Kind, &s.Line, &s.EndLine, &s.Signature); err != nil {
			symRows.Close()
			return report, err
		}
		s.Callers = len(in[s.ID])
		s.Callees = len(out[s.ID])
		s.Dispatch = len(dispatch[s.ID])
		s.Score = 1 + s.Callees
		report.Symbols = append(report.Symbols, s)
	}
	if err := symRows.Err(); err != nil {
		symRows.Close()
		return report, err
	}
	symRows.Close()
	sort.Slice(report.Symbols, func(i, j int) bool {
		a, b := report.Symbols[i], report.Symbols[j]
		if a.Score != b.Score {
			return a.Score > b.Score
		}
		if a.Callers != b.Callers {
			return a.Callers > b.Callers
		}
		if a.File != b.File {
			return a.File < b.File
		}
		return a.Line < b.Line
	})
	if len(report.Symbols) > limit {
		report.Symbols, report.Truncated = report.Symbols[:limit], true
	}
	for i := range report.Symbols {
		report.Symbols[i].ID = graph.UnscopedID(report.Symbols[i].ID)
	}
	return report, nil
}
