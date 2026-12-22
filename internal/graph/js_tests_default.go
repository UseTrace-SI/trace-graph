//go:build !treesitter

package graph

import (
	"regexp"
	"strings"
)

// jsTestRunners are the modules whose exports register tests. A default
// export or a required module that is itself a function registers one test.
var jsTestRunners = map[string]string{
	"node:test": "node", "vitest": "vitest", "@jest/globals": "jest", "bun:test": "bun",
	"mocha": "mocha", "@playwright/test": "playwright", "ava": "ava", "tape": "tape", "tap": "tap",
}

// jsTestModifiers change how a test runs. The ones in jsTestTables take
// arguments of their own first: it.each(table)(title, callback).
var (
	jsTestModifiers = wordSetShared("only concurrent sequential serial parallel failing fails each for skipIf runIf skip todo")
	jsTestTables    = wordSetShared("each for skipIf runIf")
	jsTestSkips     = wordSetShared("skip todo")
	// jsTestGlobals are the names runners define without an import. The x
	// forms skip, and the f forms run only what they mark.
	jsTestGlobals = map[string]string{"test": "test", "it": "it", "specify": "specify", "describe": "describe", "suite": "suite", "context": "context",
		"xit": "it", "xtest": "test", "xspecify": "specify", "xdescribe": "describe", "xcontext": "context", "fit": "it", "fdescribe": "describe"}
)

var jsTestCall = regexp.MustCompile(`(?m)^[ \t]*(?:await[ \t]+)?([A-Za-z_$][\w$]*(?:[ \t]*\.[ \t]*[A-Za-z_$][\w$]*)*)`)

// jsTestRegistration is one call that registers a test or a suite.
type jsTestRegistration struct {
	decl    *lexDecl
	binding string
	depth   int
	suite   bool
	// skipped tests are recognized so that their calls count for nobody.
	skipped bool
	// title is the first argument when it is a literal. A pattern has
	// placeholders that the runner fills in for each case.
	title   string
	titled  bool
	pattern bool
	runner  string
	parent  *jsTestRegistration
}

// addJSTestDeclarations makes ordinary inline test callbacks available to the
// same call and local-binding pass as named functions. A test title stays in
// the source; the graph labels the callback by its API name and location.
func addJSTestDeclarations(lang string, s *lexSource, decls []*lexDecl) []*lexDecl {
	registrations := jsTestRegistrations(lang, s, decls)
	if len(registrations) == 0 {
		return decls
	}
	out := make([]*lexDecl, 0, len(registrations))
	for _, registration := range registrations {
		out = append(out, registration.decl)
	}
	// A helper defined in a callback must not mask an import in another test.
	chainAt := lexSweep(out, func(decl *lexDecl) int { return decl.bodyStart })
	for _, decl := range decls {
		if decl.container == "" && len(chainAt(decl.offset)) != 0 {
			decl.container = lexLocalContainer
		}
	}
	return append(decls, out...)
}

// jsTestBinding is a name that registers tests: api is the runner's name for
// it, or "" for a namespace whose members are.
type jsTestBinding struct{ api, runner string }

// jsTestBindings lists the names a test file can register tests with. The
// runners that define them as globals need no import, so a name the file
// neither imports nor declares is the global one.
func jsTestBindings(lang string, s *lexSource, decls []*lexDecl) map[string]jsTestBinding {
	bindings, bound := map[string]jsTestBinding{}, map[string]bool{}
	depths := lineDepths(s)
	for _, imp := range extractImports(lang, s) {
		if imp.local == "" {
			continue
		}
		bound[imp.local] = true
		runner := jsTestRunners[imp.specifier]
		if imp.typeOnly || runner == "" || depthAt(s, depths, imp.offset) != 0 {
			continue
		}
		if form, _ := s.identAt(imp.offset); form != "import" && form != "const" {
			continue // only immutable bindings
		}
		switch _, api := jsTestSuite(imp.imported); {
		case imp.kind == "named" && api:
			bindings[imp.local] = jsTestBinding{imp.imported, runner}
		case (imp.kind == "default" || imp.kind == "require") && (runner == "node" || runner == "ava" || runner == "tape" || runner == "tap"):
			bindings[imp.local] = jsTestBinding{"test", runner}
		case imp.kind == "namespace" || imp.kind == "require":
			bindings[imp.local] = jsTestBinding{"", runner}
		}
	}
	for _, decl := range decls {
		if decl.container == "" {
			bound[decl.name] = true
		}
	}
	for _, match := range jsTopLevelBinding.FindAllStringSubmatchIndex(s.mask, -1) {
		if depthAt(s, depths, match[0]) == 0 {
			for _, name := range lexIdentifier.FindAllString(lexBindingTargets(s.mask[match[2]:match[3]]), -1) {
				bound[name] = true
			}
		}
	}
	for name, api := range jsTestGlobals {
		if !bound[name] {
			bindings[name] = jsTestBinding{api, ""}
		}
	}
	return bindings
}

var jsTopLevelBinding = regexp.MustCompile(`(?m)^[ \t]*(?:export[ \t]+)?(?:const|let|var)[ \t]+([^;\n]+)`)

// jsTestCallAt reads what the chain of names ending at an open parenthesis
// registers: the runner's API name, and where its arguments start.
func jsTestCallAt(s *lexSource, bindings map[string]jsTestBinding, chain []string, end int) (api string, skipped bool, open int, ok bool) {
	binding, ok := bindings[chain[0]]
	if !ok {
		return "", false, 0, false
	}
	skipped = binding.runner == "" && strings.HasPrefix(chain[0], "x")
	api, rest := binding.api, chain[1:]
	if api == "" {
		if len(rest) == 0 {
			return "", false, 0, false
		}
		api, rest = rest[0], rest[1:]
	}
	if _, known := jsTestSuite(api); !known {
		return "", false, 0, false
	}
	table := false
	for _, word := range rest {
		if _, known := jsTestSuite(word); known {
			api = word // test.describe(...), or t.test(...) on a required module
			continue
		}
		if !jsTestModifiers[word] {
			return "", false, 0, false
		}
		table = jsTestTables[word]
		skipped = skipped || jsTestSkips[word]
	}
	open = s.skipSpace(end)
	if table { // the cases come first: it.each(table)(title, callback)
		if literal, isLiteral := s.literals[open]; isLiteral {
			open = s.skipSpace(literal)
		} else if open < len(s.mask) && s.mask[open] == '(' {
			open = s.matching(open, len(s.mask))
			if open < 0 {
				return "", false, 0, false
			}
			open = s.skipSpace(open)
		}
	}
	if open >= len(s.mask) || s.mask[open] != '(' {
		return "", false, 0, false
	}
	return api, skipped, open, true
}

// jsTestRegistrations lists the tests and suites a file registers directly
// or inside another suite's callback, in source order.
func jsTestRegistrations(lang string, s *lexSource, decls []*lexDecl) []*jsTestRegistration {
	bindings := jsTestBindings(lang, s, decls)
	if len(bindings) == 0 {
		return nil
	}
	depths := lineDepths(s)
	var candidates []*jsTestRegistration
	for _, match := range jsTestCall.FindAllStringSubmatchIndex(s.mask, -1) {
		chain := lexIdentifier.FindAllString(s.mask[match[2]:match[3]], -1)
		name, skipped, open, ok := jsTestCallAt(s, bindings, chain, match[3])
		if !ok {
			continue
		}
		suite, _ := jsTestSuite(name)
		limit := lexStatementLimit
		if suite {
			limit = len(s.mask) - open
		}
		end := s.matching(open, limit)
		if end < 0 {
			continue
		}
		args := splitTopLevel(s.mask[open+1 : end-1])
		if len(args) < 2 {
			continue
		}
		// The callback is the second argument, or the third after options.
		start := open + 1 + len(args[0]) + 1
		params, bodyStart, bodyEnd, block, ok := jsTestCallback(s, start, start+len(args[1]))
		if !ok && len(args) > 2 {
			skipped = skipped || jsSkippedOption.MatchString(args[1])
			start += len(args[1]) + 1
			params, bodyStart, bodyEnd, block, ok = jsTestCallback(s, start, start+len(args[2]))
		}
		if !ok || (suite && !block) {
			continue
		}
		title, titled := jsTestTitle(s, open+1, open+1+len(args[0]))
		line, _ := s.position(match[0])
		lastLine, _ := s.position(bodyEnd - 1)
		decl := &lexDecl{name: name, kind: "test", container: lexLocalContainer, signature: name + " callback",
			line: line, endLine: lastLine, offset: match[0], paramStart: params, callable: true, bodyStart: bodyStart, bodyEnd: bodyEnd}
		candidates = append(candidates, &jsTestRegistration{decl: decl, binding: chain[0], depth: depths[line-1], suite: suite, skipped: skipped,
			title: title, titled: titled, pattern: titled && jsTitlePattern.MatchString(title), runner: bindings[chain[0]].runner})
	}
	if len(candidates) == 0 {
		return nil
	}
	var callables []*lexDecl
	for _, decl := range decls {
		if decl.callable && decl.bodyStart >= 0 {
			callables = append(callables, decl)
		}
	}
	for _, candidate := range candidates {
		callables = append(callables, candidate.decl)
	}
	lexAssignLocals(lang, s, callables)
	var out, suites []*jsTestRegistration
	for _, candidate := range candidates {
		for len(suites) > 0 && candidate.decl.offset >= suites[len(suites)-1].decl.bodyEnd {
			suites = suites[:len(suites)-1]
		}
		depth := 0
		if len(suites) > 0 {
			candidate.parent = suites[len(suites)-1]
			candidate.skipped = candidate.skipped || candidate.parent.skipped
			depth = depthAt(s, depths, candidate.parent.decl.bodyStart) + 1
		}
		if candidate.depth != depth {
			continue
		}
		shadowed := false
		for _, suite := range suites {
			shadowed = shadowed || suite.decl.locals[candidate.binding]
		}
		if shadowed {
			continue
		}
		candidate.decl.skipped = candidate.skipped
		out = append(out, candidate)
		if candidate.suite {
			suites = append(suites, candidate)
		}
	}
	return out
}

var (
	jsSkippedOption = regexp.MustCompile(`\b(?:skip|todo)\s*:`)
	// Runners fill in printf verbs and $name for each case.
	jsTitlePattern = regexp.MustCompile(`%[psdifjoOc#$]|\$[A-Za-z_{#]`)
)

// jsTestTitle reads a title that is one string literal.
func jsTestTitle(s *lexSource, start, end int) (string, bool) {
	title, after, ok := s.stringAt(start)
	return title, ok && s.skipSpace(after) == end
}

// jsTestsIn reads the tests one source registers.
func jsTestsIn(rel, src string) []jsTest {
	lang := relationLanguage(rel)
	s := newLexSource(lang, src)
	var out []jsTest
	for _, registration := range jsTestRegistrations(lang, s, lexDeclarations(lang, s)) {
		if registration.skipped {
			continue
		}
		test := jsTest{line: registration.decl.line, runner: registration.runner, known: true}
		for at := registration; at != nil; at = at.parent {
			test.titles = append([]string{at.title}, test.titles...)
			test.known = test.known && at.titled
			test.pattern = test.pattern || at.pattern
		}
		out = append(out, test)
	}
	return out
}

// jsTestCallback accepts a function or arrow argument and returns only its
// body range. The containing test call has already been bounded and matched.
func jsTestCallback(s *lexSource, start, end int) (params, first, last int, block, ok bool) {
	params = s.skipSpace(start)
	word, next := s.identAt(params)
	if word == "async" {
		params = s.skipSpace(next)
		word, next = s.identAt(params)
	}
	header := params
	isFunction := word == "function"
	if isFunction {
		_, params = s.identAt(next) // optional function name
		params = s.skipSpace(params)
	}
	if params >= end {
		return 0, 0, 0, false, false
	}
	if s.mask[params] == '(' {
		next = s.matching(params, end-params)
	} else if isFunction || word == "" {
		return 0, 0, 0, false, false
	}
	if next <= params || next >= end {
		return 0, 0, 0, false, false
	}
	if !isFunction {
		if next, ok = s.punctAt(next, "=>"); !ok || next >= end {
			return 0, 0, 0, false, false
		}
	}
	first = s.skipSpace(next)
	if first >= end {
		return 0, 0, 0, false, false
	}
	if s.mask[first] == '{' {
		last = s.closeBrace(first)
		return header, first, last, true, last > first && last <= end && s.skipSpace(last) == end
	}
	return header, first - 1, end, false, !isFunction
}
