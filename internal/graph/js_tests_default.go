//go:build !treesitter

package graph

import "regexp"

var jsTestCall = regexp.MustCompile(`(?m)^[ \t]*(?:([A-Za-z_$][\w$]*)[ \t]*\.[ \t]*)?([A-Za-z_$][\w$]*)[ \t]*\(`)

type jsTestRegistration struct {
	decl    *lexDecl
	binding string
	depth   int
	suite   bool
}

func jsTestAPI(name string) bool {
	switch name {
	case "test", "it", "describe", "suite":
		return true
	}
	return false
}

// addJSTestDeclarations makes ordinary inline test callbacks available to the
// same call and local-binding pass as named functions. A test title stays in
// the source; the graph labels the callback by its API name and location.
func addJSTestDeclarations(lang string, s *lexSource, decls []*lexDecl) []*lexDecl {
	named, namespaces := map[string]string{}, map[string]bool{}
	depths := lineDepths(s)
	for _, imp := range extractImports(lang, s) {
		if imp.typeOnly || imp.local == "" || (imp.specifier != "node:test" && imp.specifier != "vitest" && imp.specifier != "@jest/globals") {
			continue
		}
		if form, _ := s.identAt(imp.offset); form != "import" && form != "const" {
			continue // only immutable bindings
		}
		if depthAt(s, depths, imp.offset) != 0 {
			continue
		}
		switch {
		case imp.kind == "named" && jsTestAPI(imp.imported):
			named[imp.local] = imp.imported
		case (imp.kind == "default" || imp.kind == "require") && imp.specifier == "node:test":
			named[imp.local] = "test"
		case imp.kind == "namespace":
			namespaces[imp.local] = true
		}
	}
	if len(named)+len(namespaces) == 0 {
		return decls
	}
	var candidates []jsTestRegistration
	for _, match := range jsTestCall.FindAllStringSubmatchIndex(s.mask, -1) {
		binding := s.mask[match[4]:match[5]]
		name := named[binding]
		if match[2] >= 0 {
			binding, name = s.mask[match[2]:match[3]], s.mask[match[4]:match[5]]
			if !namespaces[binding] || !jsTestAPI(name) {
				continue
			}
		}
		if name == "" {
			continue
		}
		open := match[1] - 1
		limit := lexStatementLimit
		if name == "describe" || name == "suite" {
			limit = len(s.mask) - open
		}
		end := s.matching(open, limit)
		_, titleEnd, titleOK := s.stringAt(open + 1)
		start, comma := s.punctAt(titleEnd, ",")
		if !titleOK || !comma || start >= end-1 {
			continue
		}
		arg := splitTopLevel(s.mask[start : end-1])[0]
		params, bodyStart, bodyEnd, block, ok := jsTestCallback(s, start, start+len(arg))
		suite := name == "describe" || name == "suite"
		if !ok || (suite && !block) {
			continue
		}
		line, _ := s.position(match[0])
		lastLine, _ := s.position(bodyEnd - 1)
		decl := &lexDecl{name: name, kind: "test", container: lexLocalContainer, signature: name + " callback",
			line: line, endLine: lastLine, offset: match[0], paramStart: params, callable: true, bodyStart: bodyStart, bodyEnd: bodyEnd}
		candidates = append(candidates, jsTestRegistration{decl, binding, depths[line-1], suite})
	}
	if len(candidates) == 0 {
		return decls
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
	var out []*lexDecl
	var suites []jsTestRegistration
	for _, candidate := range candidates {
		for len(suites) > 0 && candidate.decl.offset >= suites[len(suites)-1].decl.bodyEnd {
			suites = suites[:len(suites)-1]
		}
		depth := 0
		if len(suites) > 0 {
			depth = depthAt(s, depths, suites[len(suites)-1].decl.bodyStart) + 1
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
		out = append(out, candidate.decl)
		if candidate.suite {
			suites = append(suites, candidate)
		}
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
