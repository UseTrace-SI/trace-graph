package graph

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"maps"
	"slices"
	"strings"
)

// graphSymbol is a stored declaration.
type graphSymbol struct {
	ID, File, Name, Kind, Signature string
	Line, EndLine                   int
	// container is the enclosing class, or the receiver type of a Go method.
	container string
	namespace string
}

// qualified is the name people use: Client.charge.
func (s *graphSymbol) qualified() string {
	if s.container == "" || s.container == lexLocalContainer {
		return s.Name
	}
	return s.container + "." + s.Name
}

// setContainer reads the enclosing class of a declaration in a language with
// lexical analysis from its namespace.
func (s *graphSymbol) setContainer() {
	if container, ok := strings.CutPrefix(s.namespace, "lex:"+s.File+"#"); ok {
		s.container = strings.TrimSuffix(strings.TrimSuffix(container, "#export"), "#static")
	}
}

// graphEdge is a stored use of one declaration by another.
type graphEdge struct {
	from, to string
	name     string // as written at the use
	kind     string
	evidence Evidence
	file     string
	line     int
	// stored is set when the use is inside a function that from only stores,
	// returns or registers. Something else decides whether that one runs.
	stored bool
}

type graphBase struct{ id, name string }

// graphImport is what one import statement of a file names: a declaration, a
// module file, or neither when it is outside the repository.
type graphImport struct{ symbol, module string }

// codeGraph is one repository's index in memory, for questions that follow
// many relationships at once.
type codeGraph struct {
	goModules map[string]string
	symbols   map[string]*graphSymbol
	files     map[string][]*graphSymbol // in line order
	in        map[string][]graphEdge    // uses of a declaration
	out       map[string][]graphEdge    // what a declaration uses
	// unknown holds calls without a known target, by the name they use.
	unknown  map[string][]graphEdge
	imports  map[string][]graphImport // by importing file
	bases    map[string][]graphBase   // by file, NUL and class
	subtypes map[string][]string
}

func loadCodeGraph(ctx context.Context, db *sql.DB, repo string) (*codeGraph, error) {
	g := &codeGraph{symbols: map[string]*graphSymbol{}, files: map[string][]*graphSymbol{}, in: map[string][]graphEdge{}, out: map[string][]graphEdge{},
		unknown: map[string][]graphEdge{}, imports: map[string][]graphImport{}, bases: map[string][]graphBase{}, subtypes: map[string][]string{}}
	tx, err := db.BeginTx(ctx, &sql.TxOptions{ReadOnly: true})
	if err != nil {
		return nil, err
	}
	defer tx.Rollback()
	// Read the module map in the same transaction as calls and declarations.
	var modules sql.NullString
	err = tx.QueryRowContext(ctx, `SELECT coalesce(json_extract(detail,'$.modules'),'{}')
		FROM repo_resolution WHERE repo=? AND json_extract(detail,'$.status') IN ('complete','partial','skipped')`, repo).Scan(&modules)
	if err != nil && err != sql.ErrNoRows && !strings.Contains(err.Error(), "no such table") {
		return nil, err
	}
	if modules.Valid {
		if err := json.Unmarshal([]byte(modules.String), &g.goModules); err != nil {
			return nil, err
		}
	}
	scope := scopedID(repo, "")
	rows, err := tx.QueryContext(ctx, `SELECT s.id,s.file,s.name,s.kind,s.line,COALESCE(c.end_line,s.line),COALESCE(s.signature,''),COALESCE(sc.namespace,''),COALESCE(r.receiver,'')
		FROM symbols s LEFT JOIN symbol_content c ON c.symbol_id=s.id LEFT JOIN symbol_scopes sc ON sc.symbol_id=s.id LEFT JOIN symbol_receivers r ON r.symbol_id=s.id
		WHERE s.repo=? ORDER BY s.file,s.line,s.id`, repo)
	if err != nil {
		return nil, err
	}
	for rows.Next() {
		s := &graphSymbol{}
		if err := rows.Scan(&s.ID, &s.File, &s.Name, &s.Kind, &s.Line, &s.EndLine, &s.Signature, &s.namespace, &s.container); err != nil {
			rows.Close()
			return nil, err
		}
		s.ID = strings.TrimPrefix(s.ID, scope)
		s.setContainer()
		g.symbols[s.ID] = s
		g.files[s.File] = append(g.files[s.File], s)
	}
	if err := closeRows(rows); err != nil {
		return nil, err
	}
	// An index written before stored_calls existed has no table to join.
	stored, join := "0", ""
	var tables int
	if err := tx.QueryRowContext(ctx, "SELECT count(*) FROM sqlite_master WHERE type='table' AND name='stored_calls'").Scan(&tables); err != nil {
		return nil, err
	}
	if tables > 0 {
		stored, join = "k.relation_id IS NOT NULL", " LEFT JOIN stored_calls k ON k.relation_id=r.id"
	}
	rows, err = tx.QueryContext(ctx, `SELECT r.kind,r.file,r.line,r.to_symbol,COALESCE(t.from_id,''),COALESCE(t.to_id,''),COALESCE(t.resolution,''),COALESCE(t.hint,''),`+stored+`
		FROM relations r LEFT JOIN relation_targets t ON t.relation_id=r.id`+join+` WHERE r.repo=? ORDER BY r.file,r.line,r.id`, repo)
	if err != nil {
		return nil, err
	}
	seen := map[[2]string]int{} // the edge kept for a pair, by its position in in[to]
	for rows.Next() {
		var edge graphEdge
		var resolution, hint string
		if err := rows.Scan(&edge.kind, &edge.file, &edge.line, &edge.name, &edge.from, &edge.to, &resolution, &hint, &edge.stored); err != nil {
			rows.Close()
			return nil, err
		}
		edge.from, edge.to = strings.TrimPrefix(edge.from, scope), strings.TrimPrefix(edge.to, scope)
		target := g.symbols[edge.to]
		switch edge.kind {
		case "import":
			link := graphImport{symbol: edge.to}
			if target != nil {
				link.module = target.File
			} else if resolution == "module" {
				link.module = edge.name
			}
			g.imports[edge.file] = append(g.imports[edge.file], link)
			continue
		case "extends", "implements":
			if from := g.symbols[edge.from]; from != nil {
				key := from.File + "\x00" + from.Name
				g.bases[key] = append(g.bases[key], graphBase{edge.to, edge.name})
				if target != nil {
					g.subtypes[edge.to] = append(g.subtypes[edge.to], edge.from)
				}
			}
			continue
		case "call", "dispatch", "reference", "route", "route_test":
		default:
			continue
		}
		if g.symbols[edge.from] == nil {
			continue
		}
		if target == nil {
			// A builtin or a conversion calls nothing in the repository.
			if edge.kind == "call" && resolution != "builtin_or_conversion" {
				g.unknown[edge.name] = append(g.unknown[edge.name], edge)
			}
			continue
		}
		edge.evidence = linkEvidence(edge.kind, resolution, hint, edge.file == target.File)
		// A test runs the functions in its own table of cases.
		edge.stored = edge.stored && !IsTestCode(edge.file)
		if edge.kind == "route" || edge.stored {
			edge.evidence = weaker(edge.evidence, EvidenceDynamic)
		}
		pair := [2]string{edge.from, edge.to}
		if at, ok := seen[pair]; ok {
			if kept := &g.in[edge.to][at]; edge.evidence.rank() < kept.evidence.rank() {
				*kept = edge
			}
			continue
		}
		seen[pair] = len(g.in[edge.to])
		g.in[edge.to] = append(g.in[edge.to], edge)
	}
	if err := closeRows(rows); err != nil {
		return nil, err
	}
	g.linkLocalFunctions(func(from, to string) bool { _, ok := seen[[2]string{from, to}]; return ok })
	possible := map[graphEdge]bool{} // interface calls with known implementations
	for _, edges := range g.in {
		for _, edge := range edges {
			g.out[edge.from] = append(g.out[edge.from], edge)
			if edge.kind == "dispatch" {
				possible[graphEdge{from: edge.from, name: edge.name, file: edge.file, line: edge.line}] = true
			}
		}
	}
	for name, calls := range g.unknown {
		g.unknown[name] = slices.DeleteFunc(calls, func(call graphEdge) bool {
			return possible[graphEdge{from: call.from, name: call.name, file: call.file, line: call.line}]
		})
	}
	for _, edges := range g.out {
		slices.SortFunc(edges, func(a, b graphEdge) int {
			return cmp.Or(cmp.Compare(a.file, b.file), cmp.Compare(a.line, b.line), cmp.Compare(a.to, b.to))
		})
	}
	return g, nil
}

// linkLocalFunctions connects a function declared inside another one with
// it when nothing there calls it by name: it is returned, stored or passed
// on, so running the outer one may run it.
func (g *codeGraph) linkLocalFunctions(linked func(from, to string) bool) {
	for file, symbols := range g.files {
		for i, s := range symbols {
			if s.Kind != "func" || s.container != lexLocalContainer {
				continue
			}
			var outer *graphSymbol
			for j, d := range symbols {
				if d.Line > s.Line {
					break
				}
				if i != j && d.EndLine >= s.EndLine && d.EndLine-d.Line > s.EndLine-s.Line && (outer == nil || d.EndLine-d.Line <= outer.EndLine-outer.Line) {
					outer = d
				}
			}
			if outer == nil || linked(outer.ID, s.ID) {
				continue
			}
			edge := graphEdge{from: outer.ID, to: s.ID, name: s.Name, kind: "contains", evidence: EvidenceLexical, file: file, line: s.Line}
			if !IsTestCode(file) {
				edge.stored, edge.evidence = true, EvidenceDynamic
			}
			g.in[s.ID] = append(g.in[s.ID], edge)
		}
	}
}

// members lists the methods declared on a type.
func (g *codeGraph) members(typ *graphSymbol) []*graphSymbol {
	var out []*graphSymbol
	if strings.HasSuffix(typ.File, ".go") {
		// Methods of a Go type can be in any file of its package.
		for _, symbols := range g.files {
			for _, s := range symbols {
				if s.Kind == "method" && s.container == typ.Name && s.namespace == typ.namespace {
					out = append(out, s)
				}
			}
		}
	} else {
		for _, s := range g.files[typ.File] {
			if s.Kind == "func" && s.container == typ.Name {
				out = append(out, s)
			}
		}
	}
	slices.SortFunc(out, func(a, b *graphSymbol) int { return cmp.Or(cmp.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line)) })
	return out
}

// importsFrom reports that a file imports a declaration, its class, or the
// module that declares it.
func (g *codeGraph) importsFrom(file string, s *graphSymbol) bool {
	for _, imp := range g.imports[file] {
		if imp.module != s.File {
			continue
		}
		if imp.symbol == "" || imp.symbol == s.ID {
			return true
		}
		if class := g.symbols[imp.symbol]; class != nil && s.container != "" && class.Name == s.container {
			return true
		}
	}
	return false
}

// reached is a declaration that can lead to a root, with the best way found.
type reached struct {
	symbol   *graphSymbol
	evidence Evidence
	distance int
	edge     graphEdge
	next     *reached // one step closer to the root; nil at a root
	stored   bool     // a root whose change is in a function it only hands on
}

// maxReached bounds how many callers one search visits.
const maxReached = 4000

// reach finds what can run the roots, up to depth calls away. A chain is as
// good as its weakest link; the strongest chain wins, then the shortest.
func (g *codeGraph) reach(roots []*reached, depth int) (found []*reached, more, full bool) {
	best := map[string]*reached{}
	frontier := map[string]*reached{}
	for _, root := range roots {
		best[root.symbol.ID] = root
		frontier[root.symbol.ID] = root
	}
	rooted := len(best)
	for distance := 1; len(frontier) > 0; distance++ {
		next := map[string]*reached{}
		for _, id := range slices.Sorted(maps.Keys(frontier)) {
			current := frontier[id]
			for _, edge := range g.usesOf(current) {
				evidence := weaker(current.evidence, edge.evidence)
				if known := best[edge.from]; known != nil && known.evidence.rank() <= evidence.rank() {
					continue
				}
				if known := next[edge.from]; known != nil && known.evidence.rank() <= evidence.rank() {
					continue
				}
				if distance > depth {
					return sortReached(best, roots), true, false
				}
				next[edge.from] = &reached{symbol: g.symbols[edge.from], evidence: evidence, distance: distance, edge: edge, next: current}
			}
		}
		for id, step := range next {
			best[id] = step
		}
		if len(best)-rooted > maxReached {
			return sortReached(best, roots), true, true
		}
		frontier = next
	}
	return sortReached(best, roots), false, false
}

// usesOf lists the uses of a declaration. A call by the same name whose
// target is unknown counts for a root only: following names further would
// connect everything.
func (g *codeGraph) usesOf(at *reached) []graphEdge {
	if g.testRunner(at.symbol) != "" {
		return nil // only its runner calls a test
	}
	edges := g.in[at.symbol.ID]
	if at.distance > 0 || at.next != nil {
		return edges
	}
	edges = slices.Clone(edges)
	for _, call := range g.unknown[at.symbol.Name] {
		if call.from == at.symbol.ID || !sameLanguage(call.file, at.symbol.File) {
			continue
		}
		call.to, call.evidence = at.symbol.ID, EvidenceUnknown
		if g.importsFrom(call.file, at.symbol) {
			call.evidence = EvidenceDynamic
		}
		if call.evidence == EvidenceUnknown && !IsTestCode(call.file) {
			continue
		}
		edges = append(edges, call)
	}
	return edges
}

func sameLanguage(a, b string) bool {
	family := func(file string) string {
		switch language := languageOf(file); language {
		case "typescript", "javascript":
			return "javascript"
		default:
			return language
		}
	}
	return family(a) == family(b)
}

func sortReached(best map[string]*reached, roots []*reached) []*reached {
	isRoot := map[string]bool{}
	for _, root := range roots {
		isRoot[root.symbol.ID] = true
	}
	out := make([]*reached, 0, len(best))
	for id, step := range best {
		if !isRoot[id] {
			out = append(out, step)
		}
	}
	slices.SortFunc(out, func(a, b *reached) int {
		return cmp.Or(cmp.Compare(a.evidence.rank(), b.evidence.rank()), cmp.Compare(a.distance, b.distance),
			cmp.Compare(a.symbol.File, b.symbol.File), cmp.Compare(a.symbol.Line, b.symbol.Line), cmp.Compare(a.symbol.ID, b.symbol.ID))
	})
	return out
}
