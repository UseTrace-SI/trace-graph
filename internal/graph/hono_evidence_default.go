//go:build !treesitter

package graph

import (
	"net/url"
	"regexp"
	"strings"
)

var (
	honoNew    = regexp.MustCompile(`(?m)^[ \t]*(?:export[ \t]+)?const[ \t]+([A-Za-z_$][\w$]*)\s*=\s*new\s+([A-Za-z_$][\w$]*)(?:<[^<>\n]+>)?\s*\(\s*\)[ \t]*;?[ \t\r]*$`)
	jsVariable = regexp.MustCompile(`(?m)^[ \t]*(const|let|var)[ \t]+([A-Za-z_$][\w$]*)\s*=`)
)

// writeHonoEvidence relates a test request to a literal route on the router
// that drives app.fetch. A match is candidate evidence for inspecting tests.
func writeHonoEvidence(lang, rel string, s *lexSource, decls []*lexDecl, calls []lexCall, out *fileBatch) func(lexRoute) bool {
	if lang != "javascript" && lang != "typescript" {
		return nil
	}
	testFile := IsJSTestFile(rel) && strings.Contains(s.mask, "Request")
	if !testFile && !strings.Contains(s.orig, "hono") {
		return nil
	}
	imports := extractImports(lang, s)
	depths := lineDepths(s)
	routers := honoRouters(s, imports, depths)
	if len(routers) != 0 {
		writeHonoDrivers(s, routers, calls, out)
	}
	if testFile {
		writeHonoTestRequests(s, imports, depths, decls, calls, out)
	}
	if len(routers) == 0 {
		return nil
	}
	return func(route lexRoute) bool {
		return routers[route.receiver] && depthAt(s, depths, route.offset) == 0
	}
}

func honoRouters(s *lexSource, imports []lexImport, depths []int) map[string]bool {
	bindings := map[string]bool{}
	for _, imp := range imports {
		if imp.specifier == "hono" && imp.imported == "Hono" && imp.kind == "named" &&
			!imp.typeOnly && depthAt(s, depths, imp.offset) == 0 {
			bindings[imp.local] = true
		}
	}
	routers := map[string]bool{}
	if len(bindings) != 0 {
		for _, m := range honoNew.FindAllStringSubmatchIndex(s.mask, -1) {
			statement := strings.TrimSpace(s.mask[m[0]:m[1]])
			if bindings[s.mask[m[4]:m[5]]] && depthAt(s, depths, m[0]) == 0 &&
				(strings.HasSuffix(statement, ";") || jsStatementEnds(s, m[1])) {
				routers[s.mask[m[2]:m[3]]] = true
			}
		}
	}
	return routers
}

func writeHonoDrivers(s *lexSource, routers map[string]bool, calls []lexCall, out *fileBatch) {
	for _, call := range calls {
		if call.name != "fetch" || call.from.container != "" || !strings.HasPrefix(call.hint, "lexcall\x1f") {
			continue
		}
		request := honoCallAt(s, call.offset)
		if !routers[request.qualifier] || request.end <= request.open {
			continue
		}
		params := jsParameters(s, call.from)
		first, last := request.arg(s, 0)
		if len(params) == 0 || params[0] == "" || first < 0 || strings.TrimSpace(s.mask[first:last]) != params[0] {
			continue
		}
		line, col := s.position(call.offset)
		id := goRelationID(call.from.id, "#hono", line, col)
		hint := strings.Join([]string{"lexhonodriver", call.from.id, request.qualifier}, "\x1f")
		out.relation(id, call.from.id, call.from.name, request.qualifier, "route_driver", line, hint)
	}
}

type honoCall struct {
	qualifier, name string
	open, end       int // parentheses, end is exclusive
}

func honoCallAt(s *lexSource, start int) honoCall {
	name, next := s.identAt(start)
	if name == "" {
		return honoCall{}
	}
	var qualifier string
	if dot, ok := s.punctAt(next, "."); ok {
		qualifier, name = name, ""
		name, next = s.identAt(dot)
	}
	after, ok := s.punctAt(next, "(")
	if !ok || name == "" {
		return honoCall{}
	}
	return honoCall{qualifier, name, after - 1, s.matching(after-1, lexStatementLimit)}
}

func (call honoCall) arg(s *lexSource, index int) (int, int) {
	if call.end <= call.open {
		return -1, -1
	}
	start := call.open + 1
	for i, arg := range splitTopLevel(s.mask[start : call.end-1]) {
		if i == index {
			return start, start + len(arg)
		}
		start += len(arg) + 1
	}
	return -1, -1
}

func jsParameters(s *lexSource, decl *lexDecl) []string {
	start, ok := s.punctAt(decl.paramStart, "(")
	if !ok {
		return nil
	}
	end := s.matching(start-1, lexStatementLimit)
	if end < start || end > decl.bodyStart {
		return nil
	}
	params := splitTopLevel(s.mask[start : end-1])
	for i, param := range params {
		name, _, _ := strings.Cut(param, "=")
		name, _, _ = strings.Cut(name, ":")
		name = strings.TrimSpace(name)
		if !validLexIdent(name) {
			name = ""
		}
		params[i] = name
	}
	return params
}

type honoTestHelper struct {
	driver honoCall
	pathAt int
	method string
}

func writeHonoTestRequests(s *lexSource, imports []lexImport, depths []int, decls []*lexDecl, calls []lexCall, out *fileBatch) {
	for _, imp := range imports {
		if imp.local == "Request" {
			return // only the built-in Request constructor
		}
	}
	origins := map[string]bool{}
	for _, m := range jsVariable.FindAllStringSubmatchIndex(s.mask, -1) {
		if depthAt(s, depths, m[0]) != 0 {
			continue
		}
		name := s.mask[m[4]:m[5]]
		if name == "Request" {
			return
		}
		if value, end, ok := s.stringAt(m[1]); ok && s.mask[m[2]:m[3]] == "const" && jsStatementEnds(s, end) {
			if u := honoURL(value); u != nil && u.Path == "" {
				origins[name] = true
			}
		}
	}
	helpers := map[string]honoTestHelper{}
	declared := map[string]int{}
	for _, decl := range decls {
		if decl.container != "" {
			continue
		}
		if decl.name == "Request" {
			return
		}
		declared[decl.name]++
		if helper, ok := readHonoTestHelper(s, decl, origins); ok {
			helpers[decl.name] = helper
		}
	}
	for _, observed := range calls {
		if observed.from.kind != "test" || !strings.HasPrefix(observed.hint, "lexcall\x1f") {
			continue
		}
		driver := honoCallAt(s, observed.offset)
		var key, method string
		if helper, ok := helpers[driver.name]; ok && driver.qualifier == "" && declared[driver.name] == 1 {
			start, end := driver.arg(s, helper.pathAt)
			key = routePathKey(jsLiteralArg(s, start, end))
			driver, method = helper.driver, helper.method
		} else if start, end := driver.arg(s, 0); start >= 0 && !observed.from.locals["Request"] {
			if request := jsRequest(s, start, end); request.name != "" {
				var supported bool
				method, supported = honoRequestMethod(s, request)
				if !supported {
					continue
				}
				first, last := request.arg(s, 0)
				if u := honoURL(jsLiteralArg(s, first, last)); u != nil {
					key = routePathKey(u.Path)
				}
			}
		}
		if key == "" || driver.name == "" {
			continue
		}
		line, column := s.position(observed.offset)
		hint := strings.Join([]string{"lexhonotest", driver.qualifier, driver.name, key, method}, "\x1f")
		id := goRelationID(observed.from.id, "#hono-test", line, column)
		label := "HTTP path match"
		if method != "" {
			label = "HTTP " + method + " path match"
		}
		out.relation(id, observed.from.id, observed.from.name, label, "route_test", line, hint)
	}
}

func readHonoTestHelper(s *lexSource, decl *lexDecl, origins map[string]bool) (honoTestHelper, bool) {
	if !decl.callable || decl.bodyStart < 0 || s.mask[decl.bodyStart] != '{' || decl.locals["Request"] {
		return honoTestHelper{}, false
	}
	word, next := s.identAt(decl.bodyStart + 1)
	if word != "return" || strings.ContainsRune(s.mask[next:s.skipSpace(next)], '\n') {
		return honoTestHelper{}, false
	}
	if word, after := s.identAt(next); word == "await" {
		next = after
	}
	driver := honoCallAt(s, next)
	if driver.end <= driver.open || decl.locals[driver.name] || decl.locals[driver.qualifier] {
		return honoTestHelper{}, false
	}
	tail, _ := s.punctAt(driver.end, ";")
	if s.skipSpace(tail) != decl.bodyEnd-1 {
		return honoTestHelper{}, false
	}
	first, last := driver.arg(s, 0)
	request := jsRequest(s, first, last)
	start, end := request.arg(s, 0)
	if start < 0 {
		return honoTestHelper{}, false
	}
	method, supported := honoRequestMethod(s, request)
	if !supported {
		return honoTestHelper{}, false
	}
	origin, after := s.identAt(start)
	after, plus := s.punctAt(after, "+")
	param, stop := s.identAt(after)
	if !origins[origin] || decl.locals[origin] || !plus || param == "" || s.skipSpace(stop) != s.skipSpace(end) {
		return honoTestHelper{}, false
	}
	for i, name := range jsParameters(s, decl) {
		if name == param {
			return honoTestHelper{driver: driver, pathAt: i, method: method}, true
		}
	}
	return honoTestHelper{}, false
}

// honoRequestMethod returns an empty method for dynamic options and false for
// a literal method outside the supported set. A URL-only Request defaults to GET.
func honoRequestMethod(s *lexSource, request honoCall) (string, bool) {
	start, end := request.arg(s, 1)
	if start < 0 || s.skipSpace(start) == end {
		return "GET", true
	}
	first, ok := s.punctAt(start, "{")
	if !ok {
		return "", true
	}
	stop := s.closeBrace(first - 1)
	if stop < first || s.skipSpace(stop) != s.skipSpace(end) {
		return "", true
	}
	method, found := "GET", false
	for _, field := range splitTopLevel(s.mask[first : stop-1]) {
		start, end := s.skipSpace(first), first+len(field)
		first = end + 1
		if start == end {
			continue
		}
		name, next := s.identAt(start)
		if name == "" {
			name, next, ok = s.stringAt(start)
			if !ok || strings.Contains(s.orig[start:next], "\\") {
				return "", true
			}
		}
		colon, ok := s.punctAt(next, ":")
		if !ok || name == "__proto__" {
			return "", true // shorthand, accessors, computed keys and spreads can hide a method
		}
		if name != "method" {
			continue
		}
		if found {
			return "", true
		}
		valueStart := s.skipSpace(colon)
		value, valueEnd, ok := s.stringAt(valueStart)
		if !ok || s.skipSpace(valueEnd) != s.skipSpace(end) || strings.Contains(s.orig[valueStart:valueEnd], "\\") {
			return "", true
		}
		method, found = value, true
	}
	// Fetch normalizes these six methods. PATCH is case-sensitive.
	if strings.ContainsFunc(method, func(c rune) bool { return c > 127 }) {
		return "", false
	}
	switch normalized := strings.ToUpper(method); normalized {
	case "GET", "HEAD", "POST", "PUT", "DELETE", "OPTIONS":
		return normalized, true
	}
	return method, method == "PATCH"
}

func jsRequest(s *lexSource, start, end int) honoCall {
	if start >= 0 {
		if word, after := s.identAt(start); word == "new" {
			call := honoCallAt(s, after)
			if call.qualifier == "" && call.name == "Request" && call.end > call.open && s.skipSpace(call.end) == s.skipSpace(end) {
				return call
			}
		}
	}
	return honoCall{}
}

func jsLiteralArg(s *lexSource, start, end int) string {
	if start >= 0 {
		if value, stop, ok := s.stringAt(start); ok && s.skipSpace(stop) == s.skipSpace(end) {
			return value
		}
	}
	return ""
}

func jsStatementEnds(s *lexSource, end int) bool {
	line, col := s.position(end)
	tail := strings.TrimSpace(s.lineText(line)[col-1:])
	if tail != "" {
		return tail == ";"
	}
	// Without a semicolon, only accept a token that starts a new statement.
	// A continuation could change a URL or add a prefix to new Hono().
	if s.skipSpace(end) == len(s.mask) {
		return true
	}
	switch word, _ := s.identAt(end); word {
	case "const", "let", "var", "function", "async", "export", "import":
		return true
	case "in", "instanceof", "as", "satisfies":
		return false
	}
	next := s.skipSpace(end)
	return strings.HasPrefix(s.mask[next:], "}") || honoCallAt(s, next).end > 0
}

func honoURL(value string) *url.URL {
	u, err := url.Parse(value)
	if err != nil || (u.Scheme != "https" && u.Scheme != "http") || u.Host == "" || u.User != nil ||
		u.RawPath != "" || u.RawQuery != "" || u.ForceQuery || u.Fragment != "" {
		return nil
	}
	return u
}
