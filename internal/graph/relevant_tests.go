package graph

import (
	"cmp"
	"context"
	"database/sql"
	"fmt"
	pathpkg "path"
	"regexp"
	"slices"
	"strings"
)

// Limits of one answer. The counts say how much was left out.
const (
	maxTestsPerChange   = 50
	maxCallersPerChange = 20
	maxChangedCode      = 400
	maxGuessedTests     = 5
)

// CodeRef names a declaration at a revision.
type CodeRef struct {
	File    string `json:"file"`
	Name    string `json:"name"`
	Kind    string `json:"kind"`
	Line    int    `json:"line"`
	EndLine int    `json:"end_line,omitempty"`
}

// LinkedCode is a declaration on the way to or from changed code.
type LinkedCode struct {
	CodeRef
	// Evidence is the weakest link between the two, and Distance how many
	// calls apart they are.
	Evidence Evidence `json:"evidence"`
	Distance int      `json:"distance"`
	// CallLine is where File uses the next declaration.
	CallLine int `json:"call_line,omitempty"`
}

// ChangedCode is a changed declaration, or the code of a file outside every
// declaration (kind module).
type ChangedCode struct {
	CodeRef
	ID       string      `json:"id"`
	Changed  []LineRange `json:"changed_lines"`
	Language string      `json:"language"`
	// Calls says how this language's call targets are found: types, lexical
	// or none. With none, tests cannot be found by what they call.
	Calls string `json:"call_targets"`
	// DeclarationOnly is set for a type without code of its own, such as a
	// Go struct or a TypeScript interface: no test can run it.
	DeclarationOnly bool `json:"declaration_only"`
	// Callers are the declarations outside tests that can lead here.
	Callers     []LinkedCode `json:"callers"`
	CallerCount int          `json:"caller_count"`
	// Uses are the repository's own declarations that this code uses.
	Uses []LinkedCode `json:"uses"`
	// Tests are the ones that can reach this code, best evidence first.
	Tests     []TestLink `json:"tests"`
	TestCount int        `json:"test_count"`
	// UnknownCalls counts calls of this name whose target is unknown. Any of
	// them may be a caller that the lists above miss.
	UnknownCalls int `json:"unknown_calls"`
	// More is set when the search stopped at its depth or size limit.
	More bool `json:"more"`

	// stored is set when a changed line is in a function that the
	// declaration only hands on, so running the declaration may not run it.
	stored bool
}

// TestLink says why a test was selected for changed code.
type TestLink struct {
	Test     string   `json:"test"` // CandidateTest.ID
	Evidence Evidence `json:"evidence"`
	// Direct is set when the test itself uses the changed code.
	Direct   bool `json:"direct"`
	Distance int  `json:"distance"`
	// Named is set when the test's file is named after the changed file. It
	// is a second, independent sign that the two belong together.
	Named bool `json:"named"`
	// Via lists the calls between them, from the test on.
	Via []LinkedCode `json:"via"`
	// How says in words what connects them.
	How string `json:"how"`
}

// CandidateTest is a test, or a whole file or suite when no single test is
// known to use the changed code.
type CandidateTest struct {
	ID      string `json:"id"`
	Scope   string `json:"scope"` // test, suite, file or, for changed tests, helper
	File    string `json:"file"`
	Line    int    `json:"line,omitempty"`
	EndLine int    `json:"end_line,omitempty"`
	Name    string `json:"name"`
	// Runner is go, pytest, or javascript with the runner's name when the
	// file imports it.
	Runner string `json:"runner"`
	// Package is a Go test's import path, and Class its suite or a Python
	// test's class.
	Package string `json:"package,omitempty"`
	Class   string `json:"class,omitempty"`
	// Titles are a JavaScript test's own and its suites', outermost first.
	// They are missing when one of them is computed. A pattern has
	// placeholders that the runner fills in.
	Titles  []string `json:"titles,omitempty"`
	Pattern bool     `json:"title_pattern,omitempty"`
}

// SkippedChange is a changed file, or part of one, that the analysis has
// nothing to say about.
type SkippedChange struct {
	File   string      `json:"file"`
	Lines  []LineRange `json:"lines,omitempty"`
	Reason string      `json:"reason"`
}

// Reasons for a SkippedChange.
const (
	SkippedLanguage = "unsupported_language" // no declarations or calls are read
	SkippedExcluded = "excluded"             // ignored by policy, or not a regular file
	SkippedBinary   = "binary"
	SkippedLimit    = "limit" // the file or the change is too large
)

// RelevantTests lists changed code and the tests that can reach it. A test
// that can reach code need not have run it: only a coverage report says so.
type RelevantTests struct {
	Changed []ChangedCode   `json:"changed"`
	Tests   []CandidateTest `json:"tests"`
	// Removed declarations no longer exist, so nothing can test them.
	Removed []CodeRef `json:"removed"`
	// ChangedTests were edited themselves, with scope helper for code of a
	// test file that no runner executes. That does not show they ran.
	ChangedTests []CandidateTest `json:"changed_tests"`
	Skipped      []SkippedChange `json:"skipped"`
	// Truncated is set when a list of tests is shorter than its test_count,
	// or LimitCode left something out.
	Truncated bool `json:"truncated"`
}

// LimitCode keeps the first n changed declarations and lists the others'
// lines as skipped.
func (r *RelevantTests) LimitCode(n int) {
	if n >= len(r.Changed) {
		return
	}
	r.Truncated = true
	r.Skipped = slices.Clone(r.Skipped)
	left := map[string]int{} // position in r.Skipped by file
	for _, code := range r.Changed[n:] {
		at, ok := left[code.File]
		if !ok {
			at = len(r.Skipped)
			left[code.File] = at
			r.Skipped = append(r.Skipped, SkippedChange{File: code.File, Reason: SkippedLimit})
		}
		r.Skipped[at].Lines = append(r.Skipped[at].Lines, code.Changed...)
	}
	for _, at := range left {
		r.Skipped[at].Lines = mergeLines(r.Skipped[at].Lines)
	}
	r.Changed = r.Changed[:n]
}

// Limit keeps the best tests of every changed declaration, at most n of each.
func (r *RelevantTests) Limit(n int) {
	listed := map[string]bool{}
	for i := range r.Changed {
		code := &r.Changed[i]
		code.Tests = code.Tests[:min(n, len(code.Tests))]
		r.Truncated = r.Truncated || len(code.Tests) < code.TestCount
		for _, link := range code.Tests {
			listed[link.Test] = true
		}
	}
	r.Tests = slices.DeleteFunc(slices.Clone(r.Tests), func(t CandidateTest) bool { return !listed[t.ID] })
}

// SourceReader returns a file of the analyzed revision, and false when the
// revision has none of that name or its content is not analyzed.
type SourceReader func(file string) ([]byte, bool, error)

type testPlanner struct {
	graph          *codeGraph
	read, readBase SourceReader
	// before holds the base's version of the changed files by their present
	// names, and now what the head declares.
	before   map[string]*fileView
	now      map[declaration]bool
	depth    int
	tests    map[string]CandidateTest
	jsTests  map[string][]jsTest
	packages map[string]string // Go import path by directory
}

// declaration identifies one across versions of the code.
type declaration struct{ where, name, kind string }

func place(file string, s *graphSymbol) declaration {
	return declaration{declarationPlace(file), s.qualified(), s.Kind}
}

// declarationPlace is where a name is declared: the file or, in Go, whose
// packages may move declarations between their files, the directory.
func declarationPlace(file string) string {
	if strings.HasSuffix(file, ".go") {
		return pathpkg.Dir(file)
	}
	return file
}

// ParseLineRange reads LINE or START-END.
func ParseLineRange(text string) (LineRange, error) {
	var r LineRange
	first, last, isRange := strings.Cut(text, "-")
	if _, err := fmt.Sscanf(first, "%d", &r.Start); err != nil || fmt.Sprint(r.Start) != first || r.Start < 1 {
		return r, fmt.Errorf("%q is not a line number", text)
	}
	r.End = r.Start
	if isRange {
		if _, err := fmt.Sscanf(last, "%d", &r.End); err != nil || fmt.Sprint(r.End) != last || r.End < r.Start {
			return r, fmt.Errorf("%q is not a line range such as 12-18", text)
		}
	}
	return r, nil
}

// TestsForLines finds the tests that can reach the declarations at the given
// lines of an index's files.
func TestsForLines(ctx context.Context, db *sql.DB, repo string, read SourceReader, lines map[string][]LineRange, depth int) (*RelevantTests, error) {
	var changes []fileChange
	for file, ranges := range lines {
		changes = append(changes, fileChange{Path: file, OldPath: file, Added: ranges})
	}
	return relevantTests(ctx, db, repo, read, nil, changes, depth)
}

// TestsForChange finds the tests that can reach what changed between the
// pair's commits. db must hold the head as AnalyzeForTests left it.
func (p *RevisionPair) TestsForChange(ctx context.Context, db *sql.DB, depth int) (*RelevantTests, error) {
	changes, err := p.changedLines(ctx)
	if err != nil {
		return nil, err
	}
	out, err := relevantTests(ctx, db, p.root, p.HeadSource(ctx), p.source(ctx, p.base), append(changes, p.withoutLines(changes)...), depth)
	if err != nil {
		return nil, err
	}
	tooLarge := map[string]bool{}
	for _, entry := range p.head.entries {
		if entry.regular() && entry.size > maxSourceBytes && !p.excluded(entry.file) {
			tooLarge[entry.file] = true
		}
	}
	for i := range out.Skipped {
		if skipped := &out.Skipped[i]; skipped.Reason == SkippedExcluded && tooLarge[skipped.File] {
			skipped.Reason = SkippedLimit
		}
	}
	return out, nil
}

func relevantTests(ctx context.Context, db *sql.DB, repo string, read, readBase SourceReader, changes []fileChange, depth int) (*RelevantTests, error) {
	g, err := loadCodeGraph(ctx, db, repo)
	if err != nil {
		return nil, err
	}
	p := &testPlanner{graph: g, read: read, readBase: readBase, depth: depth, before: map[string]*fileView{}, now: map[declaration]bool{}, tests: map[string]CandidateTest{}, jsTests: map[string][]jsTest{}, packages: map[string]string{}}
	if g.goModules != nil {
		p.packages = g.goTestPackages()
	}
	out := &RelevantTests{Changed: []ChangedCode{}, Tests: []CandidateTest{}, Removed: []CodeRef{}, ChangedTests: []CandidateTest{}, Skipped: []SkippedChange{}}
	slices.SortFunc(changes, func(a, b fileChange) int { return strings.Compare(a.Path, b.Path) })
	for _, s := range g.symbols {
		p.now[place(s.File, s)] = true
	}
	for _, change := range changes {
		if _, supported := FileLanguage(change.OldPath); !supported || readBase == nil {
			continue
		}
		source, ok, err := readBase(change.OldPath)
		if err != nil {
			return nil, err
		}
		if !ok {
			continue
		}
		declared, err := declarationsIn(change.OldPath, source)
		if err != nil {
			return nil, err
		}
		p.before[change.Path] = viewSource(change.OldPath, source, declared)
	}
	for _, change := range changes {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := p.addChange(out, change); err != nil {
			return nil, err
		}
	}
	if len(out.Changed) > maxChangedCode {
		for _, left := range out.Changed[maxChangedCode:] {
			out.Skipped = append(out.Skipped, SkippedChange{File: left.File, Lines: left.Changed, Reason: SkippedLimit})
		}
		out.Changed = out.Changed[:maxChangedCode]
	}
	for i := range out.Changed {
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		if err := p.link(&out.Changed[i]); err != nil {
			return nil, err
		}
	}
	for _, test := range p.tests {
		out.Tests = append(out.Tests, test)
	}
	out.Limit(maxTestsPerChange)
	slices.SortFunc(out.Tests, func(a, b CandidateTest) int {
		return cmp.Or(cmp.Compare(a.File, b.File), cmp.Compare(a.Line, b.Line), cmp.Compare(a.ID, b.ID))
	})
	return out, nil
}

// addChange sorts the changed lines of one file into declarations, tests and
// what the analysis cannot read.
func (p *testPlanner) addChange(out *RelevantTests, change fileChange) error {
	skip := func(reason string) {
		out.Skipped = append(out.Skipped, SkippedChange{File: change.Path, Lines: change.Added, Reason: reason})
	}
	support, supported := FileLanguage(change.Path)
	base := p.before[change.Path]
	switch {
	case !supported:
		skip(SkippedLanguage)
		return nil
	case change.Added == nil && change.Removed == nil && !change.Deleted:
		skip(SkippedBinary)
		return nil
	}
	if base != nil && !IsTestCode(change.OldPath) {
		for _, s := range base.declared {
			if s.Kind != "test" && s.container != lexLocalContainer && !p.now[place(change.Path, s)] {
				out.Removed = append(out.Removed, s.ref())
			}
		}
	}
	if change.Deleted {
		return nil
	}
	source, ok, err := p.read(change.Path)
	if err != nil {
		return err
	}
	if !ok {
		skip(SkippedExcluded)
		return nil
	}
	head := viewSource(change.Path, source, p.graph.files[change.Path])
	touched := map[*graphSymbol]*ChangedCode{} // nil is the code outside every declaration
	var order []*graphSymbol
	add := func(s *graphSymbol, line int) {
		code := touched[s]
		if code == nil {
			code = &ChangedCode{CodeRef: CodeRef{File: change.Path, Kind: "module"}, ID: change.Path, Language: support.Name, Calls: support.CallTargets, Callers: []LinkedCode{}, Uses: []LinkedCode{}, Tests: []TestLink{}}
			if s != nil {
				code.CodeRef, code.ID, code.DeclarationOnly = s.ref(), s.ID, s.declaresOnly()
			}
			touched[s] = code
			order = append(order, s)
		}
		code.Changed = append(code.Changed, LineRange{line, line})
		code.stored = code.stored || head.onlyHandsOn(line)
	}
	for _, r := range change.Added {
		if base == nil && p.readBase == nil && r.End > len(head.lines) {
			return fmt.Errorf("%s has only %d lines", change.Path, len(head.lines))
		}
		for line := r.Start; line <= min(r.End, len(head.lines)); line++ {
			if p.readBase == nil || head.isCode(line) {
				add(head.owner(line), line)
			}
		}
	}
	for _, removed := range change.Removed {
		if base == nil {
			break
		}
		near := max(1, removed.After)
		if slices.ContainsFunc(change.Added, func(r LineRange) bool { return r.Start == removed.After+1 }) {
			near = removed.After + 1 // other lines took their place
		}
		for line := removed.Old.Start; line <= removed.Old.End; line++ {
			if !base.isCode(line) {
				continue
			}
			// The line is gone from what declared it, wherever that is now.
			if was := base.owner(line); was == nil {
				add(nil, near)
			} else if s := head.counterpart(was, near); s != nil {
				add(s, min(max(near, head.starts[s]), s.EndLine))
			}
		}
	}
	for _, s := range order {
		code := touched[s]
		code.Changed = mergeLines(code.Changed)
		if s == nil {
			code.Line, code.EndLine = code.Changed[0].Start, code.Changed[len(code.Changed)-1].End
		} else if p.unchanged(change.Path, s, head.code(s)) {
			delete(touched, s)
		}
	}
	order = slices.DeleteFunc(order, func(s *graphSymbol) bool { return touched[s] == nil })
	slices.SortStableFunc(order, func(a, b *graphSymbol) int { return cmp.Compare(touched[a].Line, touched[b].Line) })
	for _, s := range order {
		code := touched[s]
		if IsTestCode(change.Path) || (s != nil && (s.Kind == "test" || p.graph.testRunner(s) != "")) {
			test := &CandidateTest{ID: code.ID, Scope: "helper", File: code.File, Line: code.Line, EndLine: code.EndLine, Name: code.Name}
			if s != nil {
				if known, err := p.candidate(s); err != nil {
					return err
				} else if known != nil {
					test = known
				}
			}
			out.ChangedTests = append(out.ChangedTests, *test)
			continue
		}
		out.Changed = append(out.Changed, *code)
	}
	return nil
}

// unchanged reports that the base had the same declaration: it moved, or
// only its comments or layout changed.
func (p *testPlanner) unchanged(file string, s *graphSymbol, code string) bool {
	at := place(file, s)
	for name, view := range p.before {
		// In Go it may come from another file of its package, if that one
		// no longer has it.
		if name != file && (declarationPlace(name) != declarationPlace(file) || slices.ContainsFunc(p.graph.files[name], func(d *graphSymbol) bool { return place(name, d) == at })) {
			continue
		}
		if slices.ContainsFunc(view.declared, func(d *graphSymbol) bool { return place(name, d) == at && view.code(d) == code }) {
			return true
		}
	}
	return false
}

// link fills in what uses the changed code, what it uses and which tests can
// reach it.
func (p *testPlanner) link(code *ChangedCode) error {
	s := p.graph.symbols[code.ID]
	inGo := strings.HasSuffix(code.File, ".go")
	if s == nil || s.Kind == "var" && !inGo { // who reads a variable is not recorded
		p.linkModule(code, map[string]bool{})
		return nil
	}
	root := &reached{symbol: s, stored: code.stored}
	roots := []*reached{root}
	if s.Kind == "type" {
		types := append([]*graphSymbol{s}, p.subtypes(s)...)
		for i, typ := range types {
			evidence := EvidenceTyped
			if i > 0 {
				evidence = EvidenceDynamic
			}
			for _, member := range p.graph.members(typ) {
				roots = append(roots, &reached{symbol: member, evidence: evidence, next: root})
			}
		}
	}
	root.evidence = EvidenceTyped
	if code.stored {
		root.evidence = EvidenceDynamic
	}
	found, more, _ := p.graph.reach(roots, p.depth)
	code.More = more
	for _, call := range p.graph.unknown[s.Name] {
		if sameLanguage(call.file, s.File) && call.from != s.ID {
			code.UnknownCalls++
		}
	}
	linked := map[string]bool{} // files with a selected test
	setups := map[string]*reached{}
	if packageSetup(s) {
		setups[pathpkg.Dir(s.File)] = root
	}
	for _, step := range found {
		if dir := pathpkg.Dir(step.symbol.File); packageSetup(step.symbol) && setups[dir] == nil {
			setups[dir] = step // the best one comes first
		}
		if p.graph.testRunner(step.symbol) == "" && step.symbol.Kind != "test" {
			if !IsTestCode(step.symbol.File) && step.evidence != EvidenceUnknown {
				code.CallerCount++
				if len(code.Callers) < maxCallersPerChange {
					code.Callers = append(code.Callers, LinkedCode{CodeRef: step.symbol.ref(), Evidence: step.evidence, Distance: step.distance, CallLine: step.edge.line})
				}
			}
			continue
		}
		test, err := p.candidate(step.symbol)
		if err != nil {
			return err
		}
		if test == nil {
			continue
		}
		linked[test.File] = true
		p.addTest(code, *test, testLink(step))
	}
	for _, edge := range p.graph.out[s.ID] {
		if target := p.graph.symbols[edge.to]; target != nil && target != s && len(code.Uses) < maxCallersPerChange {
			code.Uses = append(code.Uses, LinkedCode{CodeRef: target.ref(), Evidence: edge.evidence, Distance: 1, CallLine: edge.line})
		}
	}
	for dir, step := range setups {
		p.addFiles(code, linked, func(file string) bool {
			linked[file] = strings.HasSuffix(file, "_test.go") && pathpkg.Dir(file) == dir
			return linked[file]
		}, weaker(step.evidence, EvidenceImport), "runs it before its tests, through "+step.symbol.Name)
	}
	if s.Kind == "var" {
		p.linkModule(code, linked)
	} else {
		p.addFiles(code, linked, func(file string) bool { return p.graph.importsFrom(file, s) }, EvidenceImport, "imports it, without a known call")
	}
	return nil
}

// packageSetup reports a Go function that a package's test binary runs
// before every test.
func packageSetup(s *graphSymbol) bool {
	return s.Kind == "func" && (s.Name == "init" && strings.HasSuffix(s.File, ".go") || s.Name == "TestMain" && strings.HasSuffix(s.File, "_test.go"))
}

// linkModule selects the test files that load a changed module: running any
// of their tests runs its code outside the declarations.
func (p *testPlanner) linkModule(code *ChangedCode, linked map[string]bool) {
	inGo := strings.HasSuffix(code.File, ".go")
	evidence, how := EvidenceImport, "loads this file when its tests run"
	if code.stored {
		evidence, how = EvidenceDynamic, how+"; "+storedChange
	}
	p.addFiles(code, linked, func(file string) bool {
		if inGo {
			return strings.HasSuffix(file, "_test.go") && pathpkg.Dir(file) == pathpkg.Dir(code.File)
		}
		return slices.ContainsFunc(p.graph.imports[file], func(imp graphImport) bool { return imp.module == code.File })
	}, evidence, how)
}

// addFiles selects whole test files: those that import the code, and those
// named after its file.
func (p *testPlanner) addFiles(code *ChangedCode, linked map[string]bool, imports func(string) bool, evidence Evidence, how string) {
	files := map[string]bool{}
	for file := range p.graph.files {
		files[file] = true
	}
	for file := range p.graph.imports {
		files[file] = true
	}
	for file := range files {
		if linked[file] || file == code.File || !p.hasTests(file) {
			continue
		}
		link := TestLink{Distance: 1, Via: []LinkedCode{}}
		switch {
		case imports(file):
			link.Evidence, link.How = evidence, how
		case pairedTestFile(code.File, file):
			link.Evidence, link.How = EvidenceNaming, "is named after this file"
		default:
			continue
		}
		p.addTest(code, p.fileCandidate(file), link)
	}
	order := func(a, b TestLink) int {
		x, y := p.tests[a.Test], p.tests[b.Test]
		near := func(t CandidateTest) int { return -commonPrefix(t.File, code.File) }
		named := func(l TestLink) int {
			if l.Named {
				return 0
			}
			return 1
		}
		return cmp.Or(cmp.Compare(scopeRank(x.Scope), scopeRank(y.Scope)), cmp.Compare(a.Evidence.rank(), b.Evidence.rank()), cmp.Compare(named(a), named(b)),
			cmp.Compare(a.Distance, b.Distance), cmp.Compare(near(x), near(y)), cmp.Compare(x.File, y.File), cmp.Compare(x.Line, y.Line))
	}
	slices.SortStableFunc(code.Tests, order)
	// An equal name alone says little. It is worth showing when there is
	// nothing else.
	guesses := slices.IndexFunc(code.Tests, func(l TestLink) bool { return l.Evidence == EvidenceUnknown })
	if guesses >= 0 {
		last := guesses
		for last < len(code.Tests) && code.Tests[last].Evidence == EvidenceUnknown {
			last++
		}
		keep := 0
		if len(code.Tests) == last-guesses {
			keep = min(maxGuessedTests, last)
		}
		code.TestCount -= last - guesses - keep
		code.Tests = slices.Delete(code.Tests, guesses+keep, last)
	}
}

func scopeRank(scope string) int { return slices.Index([]string{"test", "suite", "file"}, scope) }

func commonPrefix(a, b string) int {
	x, y := strings.Split(pathpkg.Dir(a), "/"), strings.Split(pathpkg.Dir(b), "/")
	n := 0
	for n < len(x) && n < len(y) && x[n] == y[n] {
		n++
	}
	return n
}

func (p *testPlanner) addTest(code *ChangedCode, test CandidateTest, link TestLink) {
	link.Test, link.Named = test.ID, pairedTestFile(code.File, test.File)
	p.tests[test.ID] = test
	code.Tests = append(code.Tests, link)
	code.TestCount++
}

const storedChange = "the change is in a function that this code only hands on, so it may not have run"

// testLink describes the chain from a test to the changed code.
func testLink(step *reached) TestLink {
	link := TestLink{Evidence: step.evidence, Direct: step.distance == 1 && step.next.next == nil, Distance: step.distance, Via: []LinkedCode{}}
	var handsOn, changedStored = "", false // who only hands the next step on
	for at := step; at != nil; at = at.next {
		if at.next == nil {
			changedStored = at.stored
			break
		}
		if at != step {
			link.Via = append(link.Via, LinkedCode{CodeRef: at.symbol.ref(), Evidence: at.evidence, Distance: at.distance, CallLine: at.edge.line})
		}
		if at.edge.stored && handsOn == "" {
			handsOn = at.symbol.qualified()
		}
	}
	names := make([]string, 0, len(link.Via))
	for _, via := range link.Via {
		names = append(names, via.Name)
	}
	how := "calls it"
	switch {
	case step.edge.kind == "reference" && step.next.symbol.Kind == "var":
		how = "uses it"
	case step.edge.kind == "reference":
		how = "refers to it"
	case step.edge.kind == "route_test":
		how = "requests its route"
	}
	if len(names) > 0 {
		how = "reaches it through " + strings.Join(names, ", then ")
	}
	switch {
	case step.evidence == EvidenceUnknown:
		how = "calls something with this name; what it is could not be found out"
	case step.evidence != EvidenceDynamic:
	case handsOn != "":
		how += "; " + handsOn + " only hands the next function on, so that may not have run"
	case changedStored:
		how += "; " + storedChange
	case link.Direct && step.edge.kind == "call":
		how = "imports it and calls something with this name on an object of unknown type"
	default:
		how += ", which may lead to another implementation"
	}
	link.How = how
	return link
}

func (p *testPlanner) subtypes(s *graphSymbol) []*graphSymbol {
	var out []*graphSymbol
	seen := map[string]bool{s.ID: true}
	queue := []string{s.ID}
	for len(queue) > 0 && len(out) < 100 {
		id := queue[0]
		queue = queue[1:]
		for _, sub := range p.graph.subtypes[id] {
			if !seen[sub] {
				seen[sub] = true
				queue = append(queue, sub)
				out = append(out, p.graph.symbols[sub])
			}
		}
	}
	return out
}

func (s *graphSymbol) ref() CodeRef {
	return CodeRef{File: s.File, Name: s.qualified(), Kind: s.Kind, Line: s.Line, EndLine: s.EndLine}
}

var jsTypeOnly = regexp.MustCompile(`^\s*(?:export\s+)?(?:default\s+)?(?:declare|interface|type)\s`)

// declaresOnly reports a type without code of its own. The methods of one
// are declarations themselves. A Java interface may hold constants, so it
// does not count.
func (s *graphSymbol) declaresOnly() bool {
	if s.Kind != "type" {
		return false
	}
	switch pathpkg.Ext(s.File) {
	case ".go", ".rs":
		return true
	case ".ts", ".tsx", ".mts", ".cts":
		return jsTypeOnly.MatchString(s.Signature)
	}
	return false
}

// hasTests reports a file with something a runner would execute.
func (p *testPlanner) hasTests(file string) bool {
	return slices.ContainsFunc(p.graph.files[file], func(s *graphSymbol) bool { return p.graph.testRunner(s) != "" })
}

func (p *testPlanner) fileCandidate(file string) CandidateTest {
	test := CandidateTest{ID: file, Scope: "file", File: file, Name: pathpkg.Base(file)}
	for _, s := range p.graph.files[file] {
		if test.Runner = p.graph.testRunner(s); test.Runner != "" {
			break
		}
	}
	if test.Runner == "go" {
		test.Package = p.goPackage(pathpkg.Dir(file))
	}
	return test
}

// candidate describes a declaration as the test it is, or nil when no runner
// executes it.
func (p *testPlanner) candidate(s *graphSymbol) (*CandidateTest, error) {
	test := &CandidateTest{ID: s.ID, Scope: "test", File: s.File, Line: s.Line, EndLine: s.EndLine, Name: s.qualified(), Runner: p.graph.testRunner(s)}
	switch {
	case s.Kind == "test":
		if test.Runner == "" {
			test.Scope, test.Runner = "suite", "javascript"
		}
		known, ok := p.jsTests[s.File]
		if !ok {
			source, found, err := p.read(s.File)
			if err != nil {
				return nil, err
			}
			if found {
				known = jsTestsIn(s.File, string(source))
			}
			p.jsTests[s.File] = known
		}
		test.Name = s.Name
		for _, js := range known {
			if js.line != s.Line {
				continue
			}
			if js.runner != "" {
				test.Runner = "javascript:" + js.runner
			}
			if js.known {
				test.Titles, test.Pattern, test.Name = js.titles, js.pattern, strings.Join(js.titles, " > ")
			}
		}
	case test.Runner == "go":
		test.Package, test.Class = p.goPackage(pathpkg.Dir(s.File)), s.container
	case test.Runner == "pytest":
		test.Class = s.container
	default:
		return nil, nil
	}
	return test, nil
}

// goTestPackages binds reports to unambiguous, active Go packages only.
// If two directories can produce one report path, do not credit either.
func (g *codeGraph) goTestPackages() map[string]string {
	names := map[string]string{}
	dirs := map[string]string{}
	for file := range g.files {
		if !strings.HasSuffix(file, ".go") {
			continue
		}
		dir := pathpkg.Dir(file)
		if _, seen := names[dir]; seen {
			continue
		}
		name, ok := goImportPath(g.goModules, dir)
		if !ok {
			names[dir] = ""
			continue
		}
		if other, seen := dirs[name]; seen {
			names[other], names[dir] = "", ""
			continue
		}
		dirs[name], names[dir] = dir, name
	}
	return names
}

// goPackage is the import path of a directory: its module's path and the
// rest of the way.
func (p *testPlanner) goPackage(dir string) string {
	if known, ok := p.packages[dir]; ok || p.graph.goModules != nil {
		return known
	}
	path := ""
	if source, ok, err := p.read(pathpkg.Join(dir, "go.mod")); err == nil && ok {
		path = moduleFromText(source)
	} else if dir != "." {
		if parent := p.goPackage(pathpkg.Dir(dir)); parent != "" {
			path = parent + "/" + pathpkg.Base(dir)
		}
	}
	p.packages[dir] = path
	return path
}
