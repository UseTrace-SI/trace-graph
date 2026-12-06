package cli

import (
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"go/token"
	"io"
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

type symbolWithEnd struct {
	codeSymbol
	EndLine int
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
}

func inspectCmd() *cobra.Command {
	cmd := &cobra.Command{Use: "inspect", Short: "Inspect repository changes, paths, dead code and boundaries"}
	cmd.AddCommand(inspectChangesCmd())
	cmd.AddCommand(inspectTracePathCmd())
	cmd.AddCommand(inspectDeadCodeCmd())
	cmd.AddCommand(inspectBoundariesCmd())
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

		db, err := readIndex()
		if err != nil {
			return err
		}
		defer db.Close()
		if err := requireRepoState(ctx, db, repoPath); err != nil {
			return err
		}

		// Load symbols with end lines.
		rows, err := db.QueryContext(ctx, `SELECT s.id,s.file,s.name,s.kind,s.line,substr(COALESCE(s.signature,''),1,2048),COALESCE(c.end_line,s.line) FROM symbols s LEFT JOIN symbol_content c ON c.symbol_id=s.id WHERE s.repo=? ORDER BY s.file,s.line,s.id`, repoPath)
		if err != nil {
			return err
		}
		byFile := map[string][]symbolWithEnd{}
		for rows.Next() {
			var s symbolWithEnd
			if err := rows.Scan(&s.ID, &s.File, &s.Name, &s.Kind, &s.Line, &s.Signature, &s.EndLine); err != nil {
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
						iH.Symbols = append(iH.Symbols, sym.codeSymbol)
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
	hasHEAD := graph.LocalGitCommand(ctx, repo, "rev-parse", "--verify", "-q", "HEAD").Run() == nil
	attempts := [][]string{append(append([]string{}, gitFlags...), "diff", "HEAD", "-U0", "--no-color", "--no-ext-diff")}
	if !hasHEAD {
		attempts = [][]string{
			append(append([]string{}, gitFlags...), "diff", "--cached", "-U0", "--no-color", "--no-ext-diff"),
			append(append([]string{}, gitFlags...), "diff", "-U0", "--no-color", "--no-ext-diff"),
		}
	}
	var lastErr error
	for _, a := range attempts {
		cmd := graph.LocalGitCommand(ctx, repo, a...)
		pipe, err := cmd.StdoutPipe()
		if err != nil {
			lastErr = err
			continue
		}
		if err := cmd.Start(); err != nil {
			lastErr = err
			continue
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
		if readErr == nil && waitErr == nil {
			return string(raw), nil
		}
		if readErr != nil {
			lastErr = readErr
		} else {
			lastErr = waitErr
		}
	}
	if lastErr == nil {
		lastErr = fmt.Errorf("git diff failed")
	}
	return "", lastErr
}

func parseGitDiff(diff string) []diffHunk {
	var hunks []diffHunk
	var oldFile, newFile string
	hunkRe := regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)
	for _, line := range strings.Split(diff, "\n") {
		if strings.HasPrefix(line, "--- ") {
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
		} else if m := hunkRe.FindStringSubmatch(line); m != nil {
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
	lines := strings.Split(strings.TrimSuffix(string(out), "\n"), "\n")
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
		db, err := readIndex()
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
		symRows, err := db.QueryContext(ctx, "SELECT id,file,name,kind,line,substr(COALESCE(signature,''),1,2048) FROM symbols WHERE repo=?", repoPath)
		if err != nil {
			return err
		}
		symbols := map[string]codeSymbol{}
		for symRows.Next() {
			var s codeSymbol
			if err := symRows.Scan(&s.ID, &s.File, &s.Name, &s.Kind, &s.Line, &s.Signature); err != nil {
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

		// Reconstruct.
		pathIDs := []string{}
		cur := end.ID
		for cur != "" {
			pathIDs = append([]string{cur}, pathIDs...)
			cur = parent[cur]
			if cur == "" && pathIDs[0] != start.ID {
				// safety
				break
			}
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
	rows, err := db.QueryContext(ctx, "SELECT id,file,name,kind,line,substr(COALESCE(signature,''),1,2048) FROM symbols WHERE (name=? OR id IN (?,?)) AND repo=? ORDER BY file,line,id LIMIT 2", selector, selector, scoped, repo)
	if err != nil {
		return codeSymbol{}, err
	}
	var roots []codeSymbol
	for rows.Next() {
		var s codeSymbol
		if err := rows.Scan(&s.ID, &s.File, &s.Name, &s.Kind, &s.Line, &s.Signature); err != nil {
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
are listed unless --all is given.`, Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		ctx, cancel := context.WithTimeout(cmd.Context(), 10*time.Second)
		defer cancel()
		db, err := readIndex()
		if err != nil {
			return err
		}
		defer db.Close()
		if err := requireRepoState(ctx, db, repoPath); err != nil {
			return err
		}
		report, err := deadCode(ctx, db, repoPath, all)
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
	return cmd
}

func deadCode(ctx context.Context, db *sql.DB, repo string, all bool) (deadCodeReport, error) {
	report := deadCodeReport{Protocol: 1, Repo: repo, Symbols: []deadSymbol{}}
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
	// A partial Go type pass leaves some calls with syntax evidence only.
	goTypesComplete := true
	var complete int
	if err := db.QueryRowContext(ctx, "SELECT complete FROM repo_resolution WHERE repo=?", repo).Scan(&complete); err == nil {
		goTypesComplete = complete == 1
	} else if err != sql.ErrNoRows {
		return report, err
	}

	symRows, err := db.QueryContext(ctx, "SELECT s.id,s.file,s.name,s.kind,s.line,substr(COALESCE(s.signature,''),1,2048),COALESCE(scope.namespace,''),COALESCE(receiver.receiver,'') FROM symbols s LEFT JOIN symbol_scopes scope ON scope.symbol_id=s.id LEFT JOIN symbol_receivers receiver ON receiver.symbol_id=s.id WHERE s.repo=? AND s.kind IN ('func','method') ORDER BY s.file,s.line,s.id", repo)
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
		if err := symRows.Scan(&c.ID, &c.File, &c.Name, &c.Kind, &c.Line, &c.Signature, &c.namespace, &receiver); err != nil {
			symRows.Close()
			return report, err
		}
		c.key = c.namespace + "\x00" + c.Kind + "\x00" + receiver + "\x00" + c.Name
		declarations[c.key]++
		if !incoming[c.ID] && !isEntryPointOrTest(c.codeSymbol) {
			candidates = append(candidates, c)
		}
	}
	err = symRows.Err()
	symRows.Close()
	if err != nil {
		return report, err
	}
	for _, c := range candidates {
		confidence, reason, listed := deadCodeConfidence(c.codeSymbol, c.namespace, goTypesComplete)
		if !listed {
			continue
		}
		if confidence == "high" && declarations[c.key] > 1 {
			confidence, reason = "low", "declared in several files of its package (build variants), so calls resolve to none of them"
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

// deadCodeConfidence classifies an uncalled function or method; listed is
// false for symbols the index cannot judge at all and for public API.
func deadCodeConfidence(s codeSymbol, namespace string, goTypesComplete bool) (confidence, reason string, listed bool) {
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
	case !goTypesComplete:
		return "low", "Go type checking was partial for this index", true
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
		db, err := readIndex()
		if err != nil {
			return err
		}
		defer db.Close()
		if err := requireRepoState(ctx, db, repoPath); err != nil {
			return err
		}

		// namespace per symbol
		nsMap := map[string]string{}
		nsRows, err := db.QueryContext(ctx, "SELECT symbol_id, namespace FROM symbol_scopes WHERE repo=?", repoPath)
		if err != nil {
			return err
		}
		for nsRows.Next() {
			var id, ns string
			if err := nsRows.Scan(&id, &ns); err != nil {
				nsRows.Close()
				return err
			}
			nsMap[id] = ns
		}
		if err := nsRows.Err(); err != nil {
			nsRows.Close()
			return err
		}
		nsRows.Close()

		counts := map[string]int{}
		for _, ns := range nsMap {
			counts[ns]++
		}
		boundaries := []boundaryInfo{}
		for name, n := range counts {
			boundaries = append(boundaries, boundaryInfo{Name: name, Symbols: n})
		}
		sort.Slice(boundaries, func(i, j int) bool { return boundaries[i].Name < boundaries[j].Name })

		cross := []crossBoundaryCall{}
		// Need symbol names.
		symName := map[string]string{}
		symRows, err := db.QueryContext(ctx, "SELECT id, name FROM symbols WHERE repo=?", repoPath)
		if err != nil {
			return err
		}
		for symRows.Next() {
			var id, name string
			if err := symRows.Scan(&id, &name); err != nil {
				symRows.Close()
				return err
			}
			symName[id] = name
		}
		if err := symRows.Err(); err != nil {
			symRows.Close()
			return err
		}
		symRows.Close()

		relRows, err := db.QueryContext(ctx, `SELECT t.from_id, t.to_id, r.file, r.line FROM relation_targets t JOIN relations r ON r.id=t.relation_id WHERE r.repo=? AND r.kind='call' AND t.to_id IS NOT NULL`, repoPath)
		if err != nil {
			return err
		}
		for relRows.Next() {
			var fromID, toID, file string
			var line int
			if err := relRows.Scan(&fromID, &toID, &file, &line); err != nil {
				relRows.Close()
				return err
			}
			fromNS := nsMap[fromID]
			toNS := nsMap[toID]
			if fromNS == "" || toNS == "" || fromNS == toNS {
				continue
			}
			cross = append(cross, crossBoundaryCall{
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
			return err
		}
		relRows.Close()
		sort.Slice(cross, func(i, j int) bool {
			if cross[i].FromBoundary != cross[j].FromBoundary {
				return cross[i].FromBoundary < cross[j].FromBoundary
			}
			if cross[i].ToBoundary != cross[j].ToBoundary {
				return cross[i].ToBoundary < cross[j].ToBoundary
			}
			return cross[i].From < cross[j].From
		})

		report := boundariesReport{Protocol: 1, Repo: repoPath, Boundaries: boundaries, CrossBoundaryCalls: cross}
		if report.Boundaries == nil {
			report.Boundaries = []boundaryInfo{}
		}
		if report.CrossBoundaryCalls == nil {
			report.CrossBoundaryCalls = []crossBoundaryCall{}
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
