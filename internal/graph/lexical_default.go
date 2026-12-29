//go:build !treesitter

package graph

import (
	"regexp"
	"sort"
	"strconv"
	"strings"
)

// Declaration-aware lexical analysis for TypeScript/JavaScript, Python, Rust
// and Java. Declarations get extents (braces or indentation over masked
// source), so a symbol's source hash covers its body and calls are
// attributed to the innermost enclosing function. Calls, imports, routes and
// type relationships are written with hints that the repository-wide pass in
// lexresolve.go resolves. Local bindings never fall through to a module
// symbol. A unique nested JS function can be identified in its own scope.

type lexDecl struct {
	name, kind, container string
	signature             string
	line, endLine         int
	offset                int      // start of the declaration line
	paramStart            int      // offset just past the declared name
	initializers          [][2]int // JavaScript parameter default expressions
	bodyStart, bodyEnd    int      // body byte range; bodyStart < 0 when bodyless
	callable, scope       bool
	static                bool // statically bound member
	skipped               bool // a test that does not run
	exported              bool // JavaScript/TypeScript module export
	supers                []lexSuper
	locals                map[string]bool
	helperBlock           int                 // opening brace of a nested JS declaration's scope, zero if ineligible
	helpers               map[string]*lexDecl // local name -> unique nested declaration
	bodyDepth             int                 // brace depth before the body opens
	id                    string
}

type lexSuper struct{ kind, qualifier, name string }

type lexPattern struct {
	re       *regexp.Regexp
	kind     string // func or type
	callable bool
	scope    bool // members are declared directly inside its body
	member   bool // only matches directly inside a class or impl body
}

const (
	jsModifiers    = `(?:(?:public|private|protected|static|async|override|readonly|abstract|declare|get|set|accessor)\s+)*`
	javaModifiers  = `(?:@[\w.]+(?:\([^)]*\))?\s+)*(?:(?:public|protected|private|abstract|static|final|synchronized|native|default|strictfp|transient|sealed|non-sealed)\s+)*`
	rustVisibility = `(?:pub(?:\([^)]*\))?\s+)?`
)

var jsPatterns = []lexPattern{
	{re: regexp.MustCompile(`^\s*(?:export\s+)?(?:default\s+)?(?:declare\s+)?(?:async\s+)?function(?:\s+|\s*\*\s*)([A-Za-z_$][\w$]*)`), kind: "func", callable: true},
	{re: regexp.MustCompile(`^\s*(?:export\s+)?(?:default\s+)?(?:declare\s+)?(?:abstract\s+)?class\s+([A-Za-z_$][\w$]*)`), kind: "type", scope: true},
	{re: regexp.MustCompile(`^\s*(?:export\s+)?(?:declare\s+)?interface\s+([A-Za-z_$][\w$]*)`), kind: "type"},
	{re: regexp.MustCompile(`^\s*(?:export\s+)?(?:declare\s+)?(?:const\s+)?enum\s+([A-Za-z_$][\w$]*)`), kind: "type"},
	{re: regexp.MustCompile(`^\s*(?:export\s+)?(?:declare\s+)?type\s+([A-Za-z_$][\w$]*)\s*(?:<[^=]*>)?\s*=`), kind: "type"},
	{re: regexp.MustCompile(`^\s*(?:export\s+)?(?:const|let|var)\s+([A-Za-z_$][\w$]*)\s*(?::[^=]+)?=\s*(?:async\s+)?(?:function\b|(?:\([^)]*\)|[A-Za-z_$][\w$]*)\s*(?::[^=]+)?=>)`), kind: "func", callable: true},
	{re: regexp.MustCompile(`^\s*` + jsModifiers + `\*?\s*(#?[A-Za-z_$][\w$]*)\s*(?:<[^<>()]*>)?\s*\(`), kind: "func", callable: true, member: true},
	{re: regexp.MustCompile(`^\s*` + jsModifiers + `(#?[A-Za-z_$][\w$]*)\s*(?::[^=]+)?=\s*(?:async\s+)?(?:\([^)]*\)|[A-Za-z_$][\w$]*)\s*(?::[^=]+)?=>`), kind: "func", callable: true, member: true},
}

var lexPatterns = map[string][]lexPattern{
	"javascript": jsPatterns,
	"typescript": jsPatterns,
	"python": {
		{re: regexp.MustCompile(`^[ \t]*(?:async[ \t]+)?def[ \t]+([A-Za-z_]\w*)`), kind: "func", callable: true},
		{re: regexp.MustCompile(`^[ \t]*class[ \t]+([A-Za-z_]\w*)`), kind: "type", scope: true},
	},
	"rust": {
		{re: regexp.MustCompile(`^\s*` + rustVisibility + `(?:(?:default|const|async|unsafe|extern)\s+)*fn\s+([A-Za-z_]\w*)`), kind: "func", callable: true},
		{re: regexp.MustCompile(`^\s*` + rustVisibility + `(?:struct|enum|union|type)\s+([A-Za-z_]\w*)`), kind: "type"},
		{re: regexp.MustCompile(`^\s*` + rustVisibility + `(?:unsafe\s+)?trait\s+([A-Za-z_]\w*)`), kind: "type", scope: true},
	},
	"java": {
		{re: regexp.MustCompile(`^\s*` + javaModifiers + `(?:class|interface|enum|record|@interface)\s+([A-Za-z_$][\w$]*)`), kind: "type", scope: true},
		{re: regexp.MustCompile(`^\s*` + javaModifiers + `(?:<[^>]+>\s+)?(?:[\w$.]+(?:<[^;{}()=]*>)?(?:\[\])*\s+)?([A-Za-z_$][\w$]*)\s*\(`), kind: "func", callable: true, member: true},
	},
}

var (
	rustInlineModLine     = regexp.MustCompile(`^\s*(?:pub(?:\([^)]*\))?\s+)?mod\s+([A-Za-z_]\w*)\s*\{`)
	jsExportedLine        = regexp.MustCompile(`^\s*export\b`)
	jsExportList          = regexp.MustCompile(`(?m)^[ \t]*export[ \t]*\{([^}]*)\}[ \t]*;?[ \t]*$`)
	jsDefaultExportedLine = regexp.MustCompile(`^\s*export\s+default\b`)
	// Expressions and instances are not declarations. Require a semicolon
	// or EOF so a call continued on the next line cannot look like a name.
	jsDefaultIdentifier = regexp.MustCompile(`(?m)^[ \t]*export[ \t]+default[ \t]+([A-Za-z_$][\w$]*)[ \t]*(?:;[ \t]*\r?$|\s*\z)`)
	cjsExportAssign     = regexp.MustCompile(`(?m)^[ \t]*(?:module\.)?exports\.([A-Za-z_$][\w$]*)[ \t]*=[ \t]*([A-Za-z_$][\w$]*)[ \t]*;?[ \t]*$`)
	cjsExportObject     = regexp.MustCompile(`\bmodule\.exports\s*=\s*\{`)
	rustImpl            = regexp.MustCompile(`^\s*(?:unsafe\s+)?impl\b(?:\s*<[^{]*?>)?\s+(?:([A-Za-z_][\w:]*)(?:<[^{]*?>)?\s+for\s+)?([A-Za-z_][\w:]*)`)
	heritageWord        = regexp.MustCompile(`\b(extends|implements|permits)\b`)
	pyBases             = regexp.MustCompile(`^[ \t]*class[ \t]+[A-Za-z_]\w*[ \t]*\(`)
	lexStaticWord       = regexp.MustCompile(`\b(?:static|private)\b`)
	javaModifier        = wordSet("public protected private abstract static final synchronized native default strictfp transient sealed non-sealed")
)

var lexKeywords = map[string]map[string]bool{
	"javascript": wordSet("if for while switch catch return function typeof new delete void await yield super import require else do in of instanceof case throw with class"),
	"python":     wordSet("if elif while for return def class lambda print assert del not and or in is yield await with except raise global nonlocal super self cls"),
	"rust":       wordSet("if while for match return fn loop let impl where move as in mut ref unsafe Some None Ok Err Box Vec self Self super crate"),
	"java":       wordSet("if for while switch catch return new throw synchronized super this else do try case assert instanceof"),
}

func init() {
	lexKeywords["typescript"] = lexKeywords["javascript"]
	lexCallPatterns["typescript"] = lexCallPatterns["javascript"]
}

func wordSet(words string) map[string]bool {
	set := map[string]bool{}
	for _, word := range strings.Fields(words) {
		set[word] = true
	}
	return set
}

// lexDeclarationLanguage reports languages with declaration-aware analysis.
func lexDeclarationLanguage(lang string) bool { _, ok := lexPatterns[lang]; return ok }

func analyzeLexicalFile(lang, repo, rel, src string, out *fileBatch) (int, error) {
	s := lexSourceFor(lang, src, true)
	decls := lexDeclarations(lang, s)
	if IsJSTestFile(rel) {
		decls = addJSTestDeclarations(lang, s, decls)
	}
	// Hashes keep string literals: a literal-only edit is a source change.
	hashText := maskSource(lang, src, true)
	for _, d := range decls {
		d.id = goSymbolID(rel, d.name, d.line)
		if d.skipped {
			continue
		}
		out.namespace = lexNamespace(rel, d.container, d.static, d.exported)
		// Public aliases belong to this binding. Keep them out of the
		// local name index, including on an incremental re-resolution.
		if exposed := s.exports[d.name]; d.container == "" && len(exposed) > 0 {
			out.namespace += "#as:" + strings.Join(exposed, ",")
			// One copy per local name bounds storage even with repeated
			// declarations. The resolver still checks uniqueness.
			delete(s.exports, d.name)
		}
		out.symbol(d.id, d.name, d.kind, d.line, d.signature)
		out.content(d.id, lexContent(s, hashText, d), d.endLine)
	}
	out.namespace = lexNamespace(rel, "", false, false)
	for _, d := range decls {
		for _, super := range d.supers {
			id := d.id + "->" + super.kind + ":" + super.qualifier + "." + super.name
			out.relation(id, d.id, d.name, super.name, super.kind, d.line, "lextype\x1f"+super.qualifier)
		}
	}
	calls := lexCalls(lang, s, decls)
	for _, call := range calls {
		line, column := s.position(call.offset)
		out.relation(goRelationID(call.from.id, call.name, line, column), call.from.id, call.from.name, call.name, "call", line, call.hint)
	}
	var callables []*lexDecl
	for _, d := range decls {
		if d.callable && d.bodyStart >= 0 {
			callables = append(callables, d)
		}
	}
	hono := writeHonoEvidence(lang, rel, s, decls, calls, out)
	writeLexRelations(lang, repo, rel, s, out, func(offset int) (string, string) {
		if from := innermost(callables, offset); from != nil {
			return from.id, from.name
		}
		return "", ""
	}, func(offset int, name string) bool {
		var chain []*lexDecl
		for _, d := range callables {
			if offset > d.bodyStart && offset < d.bodyEnd {
				chain = append(chain, d)
			}
		}
		return lexBound(chain, name)
	}, hono)
	return len(decls), nil
}

// lexNamespace identifies a symbol's file, container and binding flags for
// the lexical resolver. It never contains '|', so Go resolution can never
// match it.
func lexNamespace(rel, container string, static, exported bool) string {
	namespace := "lex:" + rel + "#" + container
	if static {
		namespace += "#static"
	}
	if exported {
		namespace += "#export"
	}
	return namespace
}

// lexContent is the comment-masked declaration and body with whitespace
// runs collapsed, so comment and formatting edits do not change its hash.
func lexContent(s *lexSource, hashText string, d *lexDecl) []byte {
	end := len(s.mask)
	if d.bodyEnd > 0 {
		end = d.bodyEnd
	} else if d.endLine < len(s.lines) {
		end = s.lines[d.endLine] - 1
	}
	if end < d.offset {
		end = d.offset
	}
	return []byte(strings.Join(strings.Fields(hashText[d.offset:end]), " "))
}

// Check a clear statement boundary. A semicolon-free call on the previous
// line qualifies, but a condition such as "if (ok)" or an assignment to a
// named function expression must not introduce a new binding.
func jsDeclarationBoundary(s *lexSource, offset int) bool {
	before := strings.TrimRight(s.code[:offset], " \t\r\n")
	if len(before) == 0 {
		return false
	}
	switch before[len(before)-1] {
	case '{', ';', '}':
		return true
	}
	if !strings.Contains(s.code[len(before):offset], "\n") {
		return false
	}
	// A complete return statement can precede a hoisted declaration.
	// Do not cross an operator or mistake the operand for a binding.
	start := strings.LastIndexByte(before, '\n') + 1
	name, end := s.identAt(start)
	if name == "return" {
		if end == len(before) {
			return true
		}
		name, end = s.identAt(end)
		if name != "" && !lexKeywords["javascript"][name] && end == len(before) {
			return true
		}
	}
	if name == "" || lexKeywords["javascript"][name] {
		return false
	}
	open := s.skipSpace(end)
	return open < len(before) && s.mask[open] == '(' && s.matching(open, lexStatementLimit) == len(before)
}

// enclosingBrace tracks the actual block at successive declaration offsets.
// Depth alone cannot distinguish sibling branches. Use the declaration mask
// so quoted braces and template substitutions cannot change the block.
func enclosingBrace(s *lexSource) func(int) int {
	var stack []int
	next := 0
	return func(offset int) int {
		for ; next < offset; next++ {
			switch s.mask[next] {
			case '{':
				stack = append(stack, next)
			case '}':
				if len(stack) > 0 {
					stack = stack[:len(stack)-1]
				}
			}
		}
		if len(stack) == 0 {
			return -1
		}
		return stack[len(stack)-1]
	}
}

// lexDeclarations finds declarations line by line. Member patterns apply
// only directly inside a class/impl body; a declaration inside a function
// body is local. Bodies nest or are disjoint, so the enclosing bodies of the
// current line form a stack and the whole scan stays linear.
func lexDeclarations(lang string, s *lexSource) []*lexDecl {
	depths := lineDepths(s)
	blockAt := enclosingBrace(s)
	var decls, scopes, open []*lexDecl
	seen := map[string]bool{}
	push := func(d *lexDecl) {
		if d.bodyStart >= 0 {
			d.bodyDepth = depthAt(s, depths, d.bodyStart)
			open = append(open, d)
		}
	}
	for line := 1; line <= len(s.lines); line++ {
		text := s.lineText(line)
		start := s.lines[line-1]
		for len(open) > 0 && open[len(open)-1].bodyEnd <= start {
			open = open[:len(open)-1]
		}
		if lang == "rust" {
			if m := rustInlineModLine.FindStringSubmatch(text); m != nil {
				// Items of an inline module are not items of the file's
				// module, so the block is a scope of its own.
				module := &lexDecl{name: "mod:" + m[1], kind: "mod", offset: start, line: line, scope: true}
				lexBody(lang, s, module, start+len(m[0])-1)
				scopes = append(scopes, module)
				push(module)
				continue
			}
			if m := rustImpl.FindStringSubmatch(text); m != nil {
				_, typeName := splitRustPath(m[2])
				impl := &lexDecl{name: typeName, kind: "impl", offset: start, line: line, scope: true}
				lexBody(lang, s, impl, start+len(m[0]))
				if m[1] != "" {
					qualifier, name := splitRustPath(m[1])
					impl.supers = append(impl.supers, lexSuper{kind: "implements", qualifier: qualifier, name: name})
				}
				scopes = append(scopes, impl)
				push(impl)
				continue
			}
		}
		var enclosing, scope *lexDecl
		for i := len(open) - 1; i >= 0; i-- {
			if open[i].bodyStart < start && start < open[i].bodyEnd {
				if enclosing == nil {
					enclosing = open[i]
				}
				if open[i].scope {
					scope = open[i]
					break
				}
			}
		}
		if scope != nil && lang != "python" && depths[line-1] != scope.bodyDepth+1 {
			scope = nil // nested deeper, for example inside a method body
		}
		// A JavaScript/TypeScript line without a declaration at its start
		// may still declare a function after a statement that ends on it,
		// as in `foo(function h() {}); export function h(a: any) { ... }`.
		// Later statements are tried for function declarations only.
		declared := false
		for k := 0; k >= 0 && !declared; k = lexNextStatement(lang, text, k) {
			seg, segStart, patterns := text[k:], start+k, lexPatterns[lang]
			if k > 0 {
				patterns = patterns[:1]
			}
			for _, p := range patterns {
				m := p.re.FindStringSubmatchIndex(seg)
				if m == nil {
					continue
				}
				name := seg[m[2]:m[3]]
				if lexKeywords[lang][name] {
					break
				}
				if k > 0 && !lexParamsFollow(seg[m[3]:]) {
					break // prose such as JSX text: `{n} function calls`
				}
				if p.member && scope == nil {
					continue // a method shape outside a class body is a call
				}
				if lang == "java" && p.member && !javaMethodShape(seg[:m[2]], name, scope.name) {
					break
				}
				d := &lexDecl{name: name, kind: p.kind, offset: segStart, paramStart: segStart + m[3], line: line, callable: p.callable, scope: p.scope, signature: strings.TrimSpace(seg)}
				d.exported = (lang == "javascript" || lang == "typescript") && jsExportedLine.MatchString(seg) && !jsDefaultExportedLine.MatchString(seg)
				if scope != nil {
					d.container = scope.name
					switch {
					case lang == "rust":
						d.static = scope.kind == "impl"
					default:
						d.static = lexStaticWord.MatchString(seg[:m[2]])
					}
				}
				if enclosing != nil && enclosing.callable && (scope == nil || enclosing.bodyStart > scope.bodyStart) {
					d.container, d.static = lexLocalContainer, false
					if p.re == jsPatterns[0].re && jsDeclarationBoundary(s, segStart) {
						open := blockAt(segStart)
						if close := s.closeBrace(open); open >= enclosing.bodyStart && close > segStart && close <= enclosing.bodyEnd {
							d.helperBlock = open
						}
					}
				}
				if lang == "python" {
					pyBody(s, d, line)
				} else {
					lexBody(lang, s, d, segStart+m[3])
					if d.callable && d.bodyStart < 0 && (lang == "javascript" || lang == "typescript") {
						lexOverloadBody(lang, s, d, seg, segStart, m[3])
					}
				}
				d.supers = lexHeritage(lang, seg, m[3])
				key := d.name + "\x00" + strconv.Itoa(d.line)
				if seen[key] {
					break // one identity per name and line
				}
				seen[key] = true
				decls = append(decls, d)
				if d.scope {
					scopes = append(scopes, d)
				}
				push(d)
				declared = true
				break
			}
		}
	}
	if lang == "javascript" || lang == "typescript" {
		// Only a local export under its own name marks the declaration itself
		// as a named export. An export-from statement has no local binding.
		exported := map[string]bool{}
		s.exports = map[string][]string{}
		for _, match := range jsDefaultIdentifier.FindAllStringSubmatchIndex(s.mask, -1) {
			// A tagged template looks like a bare name in the mask.
			if s.mask[match[0]:match[1]] != s.code[match[0]:match[1]] {
				continue
			}
			name := s.mask[match[2]:match[3]]
			s.exports[name] = append(s.exports[name], "default")
		}
		for _, m := range jsExportList.FindAllStringSubmatchIndex(s.mask, -1) {
			if token, _ := s.identAt(m[1]); token == "from" && !strings.HasSuffix(strings.TrimSpace(s.mask[m[0]:m[1]]), ";") {
				continue
			}
			for _, item := range strings.Split(s.mask[m[2]:m[3]], ",") {
				name, alias, typeOnly := jsNamedSpecifier(item)
				if name != "" && !typeOnly {
					s.exports[name] = append(s.exports[name], alias)
					if name == alias {
						exported[name] = true
					}
				}
			}
		}
		// CommonJS: `exports.f = f` and shorthand `module.exports = { f }`
		// entries export the local f; `{ f: g }` exports g as f and is
		// left out.
		for _, m := range cjsExportAssign.FindAllStringSubmatch(s.mask, -1) {
			if m[1] == m[2] {
				exported[m[1]] = true
			}
		}
		for _, m := range cjsExportObject.FindAllStringIndex(s.mask, -1) {
			if end := s.closeBrace(m[1] - 1); end > 0 {
				for _, entry := range splitTopLevel(s.mask[m[1] : end-1]) {
					key, value, found := strings.Cut(entry, ":")
					key, value = strings.TrimSpace(key), strings.TrimSpace(value)
					if validLexIdent(key) && (!found || key == value) {
						exported[key] = true
					}
				}
			}
		}
		for _, d := range decls {
			if d.container == "" && jsDefaultExportedLine.MatchString(d.signature) {
				s.exports[d.name] = append(s.exports[d.name], "default")
			}
			if d.container == "" && exported[d.name] {
				d.exported = true
			}
		}
	}
	assigned := lexAssignments(lang, s, decls)
	for _, d := range decls {
		if d.helperBlock != 0 && len(assigned[d.name]) != 0 {
			d.helperBlock = 0
		}
		if (d.callable || d.scope && s.exports != nil) && d.container == "" {
			for _, line := range assigned[d.name] {
				if line != d.line {
					// A reassigned binding holds a function value: calls
					// through it are dynamic, so it is never a target.
					d.container = lexLocalContainer
					break
				}
			}
		}
	}
	types := map[string]*lexDecl{}
	for _, d := range decls {
		if d.kind == "type" && d.container == "" && types[d.name] == nil {
			types[d.name] = d
		}
	}
	for _, scope := range scopes {
		if scope.kind == "impl" && len(scope.supers) > 0 && types[scope.name] != nil {
			// `impl Trait for Type` relates Type to Trait.
			types[scope.name].supers = append(types[scope.name].supers, scope.supers...)
		}
	}
	sort.SliceStable(decls, func(i, j int) bool { return decls[i].offset < decls[j].offset })
	return decls
}

var lexAssignmentPatterns = map[string]*regexp.Regexp{
	"javascript": regexp.MustCompile(`(?m)(?:^|[^.\w$])([A-Za-z_$][\w$]*)\s*(?:[-+*/|&]|\?\?|\|\||&&)?=(?:[^=>]|$)`),
	"typescript": regexp.MustCompile(`(?m)(?:^|[^.\w$])([A-Za-z_$][\w$]*)\s*(?:[-+*/|&]|\?\?|\|\||&&)?=(?:[^=>]|$)`),
	"python":     regexp.MustCompile(`(?m)^([A-Za-z_]\w*)\s*(?::[^=\n]+)?=[^=]`),
}

// previousJSWord returns a standalone word immediately before a binding.
// The caller supplies masked code, so a comment counts as whitespace.
func previousJSWord(code string, offset int) string {
	head := strings.TrimRight(code[:offset], " \n\r\t")
	i := len(head)
	for i > 0 && lexIdentByte(head[i-1], true) {
		i--
	}
	if i > 0 && head[i-1] == '.' {
		return ""
	}
	return head[i:]
}

// lexAssignments maps each assigned name to the lines assigning it. Plain
// writes inside closures can modify a module binding, whereas initializers
// of local declarations only bind the local name.
func lexAssignments(lang string, s *lexSource, decls []*lexDecl) map[string][]int {
	assigned := map[string][]int{}
	if pattern := lexAssignmentPatterns[lang]; pattern != nil {
		code := s.mask
		if s.callMask != "" {
			code = s.callMask
		}
		var scopeAt func(int) []*lexDecl
		if lang == "javascript" || lang == "typescript" {
			var functions []*lexDecl
			for _, d := range decls {
				if d.callable && d.bodyStart >= 0 {
					functions = append(functions, d)
				}
			}
			scopeAt = lexSweep(functions, func(d *lexDecl) int { return d.bodyStart })
		}
		parameters := map[*lexDecl]map[string]bool{}
		for _, m := range pattern.FindAllStringSubmatchIndex(code, -1) {
			if scopeAt != nil {
				scope := scopeAt(m[2])
				switch previousJSWord(code, m[2]) {
				case "const", "let", "var":
					if len(scope) != 0 {
						continue
					}
				case "extends":
					if lang == "typescript" {
						continue // type parameter constraint, e.g. T extends Key = Key
					}
				}
				if len(scope) != 0 {
					owner := scope[len(scope)-1]
					if _, ok := parameters[owner]; !ok {
						parameters[owner] = jsSimpleParameters(s, owner)
					}
					if parameters[owner][code[m[2]:m[3]]] {
						continue // writing to a parameter cannot reassign a module function
					}
				}
			}
			line, _ := s.position(m[2])
			assigned[code[m[2]:m[3]]] = append(assigned[code[m[2]:m[3]]], line)
		}
	}
	return assigned
}

// javaMethodShape rejects statements that look like declarations: a member
// without a return type must be a constructor of its class.
func javaMethodShape(head, name, container string) bool {
	types := 0
	for _, word := range strings.Fields(head) {
		if lexKeywords["java"][word] || strings.ContainsAny(word, "=+") {
			return false
		}
		if !javaModifier[word] && !strings.HasPrefix(word, "@") {
			types++
		}
	}
	return types > 0 || name == container
}

// lineDepths records the brace depth at the start of each line.
func lineDepths(s *lexSource) []int {
	depths := make([]int, len(s.lines))
	level, line := 0, 0
	for i := 0; i <= len(s.mask); i++ {
		for line < len(s.lines) && s.lines[line] == i {
			depths[line] = level
			line++
		}
		if i == len(s.mask) {
			break
		}
		switch s.mask[i] {
		case '{':
			level++
		case '}':
			if level > 0 {
				level--
			}
		}
	}
	return depths
}

// depthAt is the brace depth just before offset.
func depthAt(s *lexSource, depths []int, offset int) int {
	line, _ := s.position(offset)
	level := depths[line-1]
	for i := s.lines[line-1]; i < offset; i++ {
		switch s.mask[i] {
		case '{':
			level++
		case '}':
			if level > 0 {
				level--
			}
		}
	}
	return level
}

// lexBody finds a declaration body after its name: the brace body that
// starts before a statement-ending ';', or the expression after an arrow.
// Once the declaration's brackets are balanced, a line break ends the search
// unless the next line continues the declaration. A bodyless declaration (a
// TypeScript overload or a type alias written without semicolons) therefore
// never takes a later declaration's body, and each search is bounded.
// lexOverloadBody gives a bodyless TypeScript function declaration the body
// of a later declaration of the same name on its line, as in
// `function f(a: string): void; function f(a: any) { ... }`. The line holds
// one identity, which then describes the implementation rather than the
// overload signature. A candidate must start a statement at the signature's
// nesting level (after `;` or `}`, optionally behind export, default, async
// or declare): a same-named function expression passed as an argument or a
// declaration inside another body is a different function.
func lexOverloadBody(lang string, s *lexSource, d *lexDecl, text string, start, after int) {
	rest := text[after:]
	if !strings.Contains(rest, "function") {
		return
	}
	later := regexp.MustCompile(`\bfunction(?:\s+|\s*\*\s*)` + regexp.QuoteMeta(d.name))
	for _, m := range later.FindAllStringIndex(rest, -1) {
		if m[1] < len(rest) && (rest[m[1]] >= 0x80 || lexIdentByte(rest[m[1]], true)) {
			continue // a longer name
		}
		if !lexStatementStart(rest[:m[0]]) || !lexBalanced(rest[:m[0]]) {
			continue
		}
		candidate := *d
		lexBody(lang, s, &candidate, start+after+m[1])
		if candidate.bodyStart >= 0 {
			d.paramStart = start + after + m[1]
			d.bodyStart, d.bodyEnd, d.endLine = candidate.bodyStart, candidate.bodyEnd, candidate.endLine
			return
		}
	}
}

// lexNextStatement returns the offset after the next `;` or `}` of a
// JavaScript/TypeScript line, from offset from, that ends a statement at the
// nesting level the line starts at and is followed by a word that can start
// a function declaration, or -1. Offset from is at that level, so successive
// calls scan the line once.
func lexNextStatement(lang, text string, from int) int {
	if lang != "javascript" && lang != "typescript" {
		return -1
	}
	depth := 0
	for i := from; i < len(text); i++ {
		switch text[i] {
		case '{', '(', '[':
			depth++
			continue
		case ')', ']':
			if depth--; depth < 0 {
				return -1
			}
			continue
		case '}':
			if depth--; depth < 0 {
				return -1
			}
		case ';':
		default:
			continue
		}
		if depth != 0 {
			continue
		}
		next := strings.TrimLeft(text[i+1:], " \t")
		for _, word := range []string{"function", "export", "default", "declare", "async"} {
			if strings.HasPrefix(next, word) {
				return i + 1
			}
		}
	}
	return -1
}

// lexParamsFollow reports whether rest, the text after a declared function
// name, opens a parameter list, optionally after type parameters: `(a)` or
// `<T>(a)`. A function declared after another statement on the same line must
// have one, which keeps prose (for example JSX text) from declaring symbols.
func lexParamsFollow(rest string) bool {
	rest = strings.TrimLeft(rest, " \t")
	if strings.HasPrefix(rest, "<") {
		depth := 0
		for i := 0; i < len(rest); i++ {
			switch rest[i] {
			case '<':
				depth++
			case '>':
				if depth--; depth == 0 {
					rest = strings.TrimLeft(rest[i+1:], " \t")
					return strings.HasPrefix(rest, "(")
				}
			}
		}
		return false
	}
	return strings.HasPrefix(rest, "(")
}

// lexStatementStart reports whether masked code ending in before leaves the
// next token at the start of a statement.
func lexStatementStart(before string) bool {
	for {
		before = strings.TrimRight(before, " \t")
		trimmed := false
		for _, keyword := range []string{"export", "default", "async", "declare"} {
			if strings.HasSuffix(before, keyword) && (len(before) == len(keyword) || !lexIdentByte(before[len(before)-len(keyword)-1], true) && before[len(before)-len(keyword)-1] < 0x80) {
				before = before[:len(before)-len(keyword)]
				trimmed = true
				break
			}
		}
		if !trimmed {
			break
		}
	}
	return strings.HasSuffix(before, ";") || strings.HasSuffix(before, "}")
}

// lexBalanced reports whether masked code closes every bracket it opens and
// never closes one it did not open.
func lexBalanced(code string) bool {
	depth := 0
	for i := 0; i < len(code); i++ {
		switch code[i] {
		case '{', '(', '[':
			depth++
		case '}', ')', ']':
			if depth--; depth < 0 {
				return false
			}
		}
	}
	return depth == 0
}

func lexBody(lang string, s *lexSource, d *lexDecl, from int) {
	d.bodyStart, d.bodyEnd, d.endLine = -1, -1, d.line
	parens, arrow := 0, -1
	typed := false
	for i := from; i < len(s.mask) && i-from < lexStatementLimit; i++ {
		c := s.mask[i]
		switch {
		case c == '(' || c == '[':
			parens++
		case c == ')' || c == ']':
			parens--
		case parens > 0:
		case c == ':' && d.callable && lang == "typescript" && arrow < 0:
			typed = true
		case c == '=' && i+1 < len(s.mask) && s.mask[i+1] == '>':
			arrow = i + 2
			i++
		case c == '{':
			end := s.closeBrace(i)
			if end < 0 {
				return
			}
			// A return annotation may itself contain object types, e.g.
			// Promise<{ value: T } | { error: string }>. Skip only braces
			// where a type is expected. Quoted literal types count as values.
			if typed && arrow < 0 {
				prefix := strings.TrimRight(s.code[from:i], " \t\r\n")
				if len(prefix) > 0 && strings.IndexByte(":<,|&?", prefix[len(prefix)-1]) >= 0 {
					i = end - 1
					continue
				}
			}
			d.bodyStart, d.bodyEnd = i, end
			d.endLine, _ = s.position(end - 1)
			return
		case c == ';':
			if arrow >= 0 {
				d.bodyStart, d.bodyEnd = arrow, i
			}
			d.endLine, _ = s.position(i)
			return
		case c == '\n':
			if arrow >= 0 && strings.TrimSpace(s.mask[arrow:i]) != "" {
				d.bodyStart, d.bodyEnd = arrow, i
				d.endLine, _ = s.position(i)
				return
			}
			if arrow < 0 && !lexContinues(s, i) {
				d.endLine, _ = s.position(i)
				return
			}
		}
	}
}

var (
	lexContinuationSuffixes = []string{",", "(", "[", "=", "|", "&", "<", ":", "=>", "->", "+", "-", "*", ".", "?", "extends", "implements", "throws"}
	lexContinuationPrefixes = []string{"{", "|", "&", ".", "?", ":", "=>", "->", "where", "throws", "extends", "implements", ")", ">", ",", "+", "-", "="}
)

// codeLine returns a 1-based line with comments masked and string literals
// shown as x.
func (s *lexSource) codeLine(line int) string {
	if line < 1 || line > len(s.lines) {
		return ""
	}
	start, end := s.lines[line-1], len(s.code)
	if line < len(s.lines) {
		end = s.lines[line] - 1
	}
	return s.code[start:end]
}

// lexContinues reports whether a declaration continues past the line break
// at i: its line ends with an operator or opening bracket, or the next
// non-blank line opens the body or continues a clause. String literals
// count as operands, so `type Mode = 'a' | 'b'` ends with its line.
func lexContinues(s *lexSource, i int) bool {
	line, _ := s.position(i)
	if text := strings.TrimRight(s.codeLine(line), " \t\r"); text != "" {
		for _, suffix := range lexContinuationSuffixes {
			if strings.HasSuffix(text, suffix) {
				return true
			}
		}
	}
	for next := line + 1; next <= len(s.lines) && next <= line+8; next++ {
		text := strings.TrimSpace(s.codeLine(next))
		if text == "" {
			continue
		}
		for _, prefix := range lexContinuationPrefixes {
			if strings.HasPrefix(text, prefix) {
				return true
			}
		}
		return false
	}
	return false
}

// pyBody extends a Python def or class over its indented block, past a
// multi-line signature.
func pyBody(s *lexSource, d *lexDecl, line int) {
	head := s.lineText(line)
	indent := len(head) - len(strings.TrimLeft(head, " \t"))
	parens := strings.Count(head, "(") - strings.Count(head, ")")
	end := line
	for next := line + 1; next <= len(s.lines); next++ {
		text := s.lineText(next)
		if parens > 0 {
			parens += strings.Count(text, "(") - strings.Count(text, ")")
			end = next
			continue
		}
		if strings.TrimSpace(text) == "" {
			continue
		}
		if len(text)-len(strings.TrimLeft(text, " \t")) <= indent {
			break
		}
		end = next
	}
	d.endLine = end
	d.bodyStart, d.bodyEnd = s.lines[line-1], len(s.mask)
	if end < len(s.lines) {
		d.bodyEnd = s.lines[end] - 1
	}
}

// lexHeritage reads extends/implements clauses of a class declaration line.
func lexHeritage(lang, text string, nameEnd int) []lexSuper {
	var supers []lexSuper
	add := func(kind, list string) {
		for _, item := range splitTopLevel(list) {
			item = strings.TrimSpace(item)
			if i := strings.IndexAny(item, "<("); i >= 0 {
				item = strings.TrimSpace(item[:i])
			}
			qualifier, name := "", item
			if i := strings.LastIndexByte(item, '.'); i >= 0 {
				qualifier, name = item[:i], item[i+1:]
			}
			if validLexIdent(name) && (qualifier == "" || validLexIdent(qualifier)) && name != "object" && name != "Object" {
				supers = append(supers, lexSuper{kind: kind, qualifier: qualifier, name: name})
			}
		}
	}
	tail := text[nameEnd:]
	switch lang {
	case "python":
		if pyBases.MatchString(text) {
			open := strings.IndexByte(text, '(')
			if close := strings.LastIndexByte(text, ')'); close > open {
				var bases []string
				for _, base := range splitTopLevel(text[open+1 : close]) {
					if !strings.Contains(base, "=") {
						bases = append(bases, base)
					}
				}
				add("extends", strings.Join(bases, ","))
			}
		}
	case "javascript", "typescript", "java":
		if brace := strings.IndexByte(tail, '{'); brace >= 0 {
			tail = tail[:brace]
		}
		words := heritageWord.FindAllStringSubmatchIndex(tail, -1)
		for i, m := range words {
			end := len(tail)
			if i+1 < len(words) {
				end = words[i+1][0]
			}
			if kind := tail[m[2]:m[3]]; kind != "permits" {
				add(kind, tail[m[1]:end])
			}
		}
	}
	return supers
}

type lexCall struct {
	offset int
	from   *lexDecl
	name   string
	hint   string
}

var lexCallPatterns = map[string]*regexp.Regexp{
	"javascript": regexp.MustCompile(`(?:([A-Za-z_$][\w$]*)\s*\.\s*)?([A-Za-z_$][\w$]*)\s*(?:<[^<>()]*>)?\s*\(`),
	"python":     regexp.MustCompile(`(?:([A-Za-z_]\w*)\s*\.\s*)?([A-Za-z_]\w*)\s*\(`),
	"rust":       regexp.MustCompile(`((?:[A-Za-z_]\w*::)+)?([A-Za-z_]\w*)\s*(?:::\s*<[^()]*>)?\s*\(`),
	"java":       regexp.MustCompile(`(?:([A-Za-z_$][\w$]*)\s*\.\s*)?([A-Za-z_$][\w$]*)\s*\(`),
}

// lexCalls attributes call sites to the innermost enclosing callable. Member
// calls on expressions (a.b.c(), f().g()) and constructor calls are not
// observed. Calls on this/self are, without a target: a subclass decides it.
func lexCalls(lang string, s *lexSource, decls []*lexDecl) []lexCall {
	if s.callMask != "" {
		copy := *s
		copy.mask = s.callMask
		s = &copy
	}
	var callables []*lexDecl
	for _, d := range decls {
		if d.callable && d.bodyStart >= 0 {
			callables = append(callables, d)
		}
	}
	lexAssignLocals(lang, s, callables)
	var modules [][2]int
	if lang == "rust" {
		modules = rustInlineMods(s)
	}
	// Calls arrive in offset order, so the bodies enclosing the current call
	// form a stack (innermost last).
	chainAt := lexSweep(callables, func(d *lexDecl) int {
		if len(d.initializers) > 0 {
			return d.initializers[0][0]
		}
		return d.bodyStart
	})
	var calls []lexCall
	for _, m := range lexCallPatterns[lang].FindAllStringSubmatchIndex(s.mask, -1) {
		start := m[0]
		if start > 0 {
			before := s.mask[start-1]
			js := lang == "javascript" || lang == "typescript"
			spread := js && start >= 3 && s.mask[start-3:start] == "..."
			if (before == '.' && !spread) || lexIdentByte(before, true) || (before == ':' && !js) || before == '#' {
				continue
			}
		}
		name := s.mask[m[4]:m[5]]
		qualifier := ""
		if m[2] >= 0 {
			qualifier = strings.TrimSuffix(s.mask[m[2]:m[3]], "::")
		}
		if lexKeywords[lang][name] {
			continue
		}
		if prefix := strings.TrimRight(s.mask[max(0, start-9):start], " \t"); strings.HasSuffix(prefix, "new") || strings.HasSuffix(prefix, "def") || strings.HasSuffix(prefix, "fn") || strings.HasSuffix(prefix, "function") || strings.HasSuffix(prefix, "class") {
			continue
		}
		chain := chainAt(start)
		if len(chain) == 0 {
			continue
		}
		from := chain[len(chain)-1]
		if start < from.bodyStart && !insideRanges(from.initializers, start) {
			continue // type members and other non-executable parts of a signature
		}
		if from.skipped || (start < from.paramStart && name == from.name) {
			continue
		}
		if line, _ := s.position(start); line == from.line && name == from.name {
			continue // the declaration itself
		}
		local := name
		if qualifier != "" {
			local = strings.Split(qualifier, "::")[0]
		}
		hint := "lexcall\x1f" + qualifier + "\x1f" + from.container
		// Java method names and variables are separate namespaces, so there
		// only qualifiers can be shadowed. Inside a Rust inline module only
		// absolute crate:: paths are resolved: its scope is not the file's.
		if (lang != "java" || qualifier != "") && lexBound(chain, local) {
			hint = "lexlocal"
			if qualifier == "" && (lang == "javascript" || lang == "typescript") {
				for i := len(chain) - 1; i >= 0; i-- {
					scope := chain[i]
					if scope.locals[name] {
						if helper := scope.helpers[name]; helper != nil && start > helper.helperBlock && start < s.closeBrace(helper.helperBlock) {
							hint = "lexnested\x1f" + strconv.Itoa(helper.line)
						}
						break
					}
				}
			}
		}
		if insideRanges(modules, start) && !strings.HasPrefix(qualifier, "crate") {
			hint = "lexlocal"
		}
		switch qualifier {
		case "this", "self", "cls", "super":
			hint = "lexlocal"
		}
		calls = append(calls, lexCall{offset: start, from: from, name: name, hint: hint})
	}
	return calls
}

func innermost(callables []*lexDecl, offset int) *lexDecl {
	var best *lexDecl
	for _, d := range callables {
		if d.bodyStart >= 0 && offset > d.bodyStart && offset < d.bodyEnd && (best == nil || d.bodyStart > best.bodyStart) {
			best = d
		}
	}
	return best
}

var (
	lexIdentifier = regexp.MustCompile(`[A-Za-z_$][\w$]*`)
	lexLocalDecls = map[string][]*regexp.Regexp{
		"javascript": {
			regexp.MustCompile(`\b(?:const|let|var)\s+([^;\n]+)`),
			regexp.MustCompile(`\b(?:function|class)\s*\*?\s*([A-Za-z_$][\w$]*)`),
			regexp.MustCompile(`\bcatch\s*\(\s*([^)]*)\)`),
			regexp.MustCompile(`\(([^()]*)\)\s*(?::[^=>{]*)?=>`),
			regexp.MustCompile(`\b([A-Za-z_$][\w$]*)\s*=>`),
		},
		"python": {
			regexp.MustCompile(`(?m)^[ \t]*([A-Za-z_][\w, \t\[\]()*]*?)\s*(?::[^=\n]+)?=[^=]`),
			regexp.MustCompile(`\bfor\s+([^:\n]+?)\s+in\b`),
			regexp.MustCompile(`\bas\s+([A-Za-z_]\w*)`),
			regexp.MustCompile(`\b(?:global|nonlocal|import)\s+([^\n]+)`),
			regexp.MustCompile(`\b(?:def|class)\s+([A-Za-z_]\w*)`),
			regexp.MustCompile(`\blambda\s+([^:]*):`),
		},
		"rust": {
			regexp.MustCompile(`\blet\s+([^=;]+)`),
			regexp.MustCompile(`\|([^|]*)\|`),
			regexp.MustCompile(`\bfor\s+([^{]+?)\s+in\b`),
			regexp.MustCompile(`\bfn\s+([A-Za-z_]\w*)`),
		},
		"java": {
			regexp.MustCompile(`\b[\w$.<>\[\]]+\s+([a-z_$][\w$]*)\s*(?:[=;:,)])`),
			regexp.MustCompile(`\(([^()]*)\)\s*->`),
			regexp.MustCompile(`\b([a-z_$][\w$]*)\s*->`),
		},
	}
)

func init() { lexLocalDecls["typescript"] = lexLocalDecls["javascript"] }

// lexSweep answers "which callables contain this offset" for non-decreasing
// offsets in linear total time. start gives the offset a callable's scope
// begins at; scopes nest or are disjoint.
func lexSweep(callables []*lexDecl, start func(*lexDecl) int) func(int) []*lexDecl {
	sorted := append([]*lexDecl(nil), callables...)
	sort.SliceStable(sorted, func(i, j int) bool { return start(sorted[i]) < start(sorted[j]) })
	var open []*lexDecl
	next := 0
	return func(offset int) []*lexDecl {
		for next < len(sorted) && start(sorted[next]) < offset {
			open = append(open, sorted[next])
			next++
		}
		kept := open[:0]
		for _, d := range open {
			if d.bodyEnd > offset {
				kept = append(kept, d)
			}
		}
		open = kept
		var chain []*lexDecl
		for _, d := range open {
			if offset > start(d) && offset < d.bodyEnd {
				chain = append(chain, d)
			}
		}
		return chain
	}
}

// lexAssignLocals records every parameter and local binding once, on the
// innermost function whose scope contains it. A name is then local to a call
// when any function enclosing the call binds it, which also covers closures
// capturing an outer parameter. Over-approximation only leaves calls
// unresolved.
func lexAssignLocals(lang string, s *lexSource, callables []*lexDecl) {
	// A Python function's scope starts after its name: the def line holds
	// its own name (bound in the enclosing scope) and its parameters.
	scopeStart := func(d *lexDecl) int {
		if d.kind == "test" {
			return d.paramStart - 1 // callback parameters belong to this test, including inside a suite
		}
		if lang == "python" {
			return d.paramStart
		}
		return d.bodyStart
	}
	declarations := map[int]*lexDecl{}
	for _, d := range callables {
		d.locals = map[string]bool{}
		d.helpers = nil
		if d.helperBlock != 0 && !d.skipped {
			declarations[d.paramStart] = d
		}
		d.initializers = nil
		header := s.mask[d.paramStart:max(d.paramStart, min(len(s.mask), d.paramStart+lexStatementLimit))]
		if open := strings.IndexByte(header, '('); open >= 0 && (d.bodyStart < 0 || d.paramStart+open < d.bodyStart || lang == "python") {
			if close := s.matching(d.paramStart+open, lexStatementLimit); close > 0 {
				at := d.paramStart + open + 1
				for _, param := range splitTopLevel(s.mask[at : close-1]) {
					if (lang == "javascript" || lang == "typescript") && close <= d.bodyStart {
						if fields, defaults, ok := jsDestructuredParameter(s, at, param); ok {
							for _, field := range fields {
								d.locals[field] = true
							}
							d.initializers = append(d.initializers, defaults...)
							at += len(param) + 1
							continue
						}
						if eq := jsParameterDefault(param); eq >= 0 {
							d.initializers = append(d.initializers, [2]int{at + eq, at + len(param)})
						}
					}
					for _, word := range lexParamNames(lang, param) {
						d.locals[word] = true
					}
					at += len(param) + 1
				}
			}
		} else if arrow := strings.Index(header, "=>"); arrow >= 0 {
			for _, word := range lexIdentifier.FindAllString(header[:arrow], -1) {
				d.locals[word] = true
			}
		}
	}
	for _, pattern := range lexLocalDecls[lang] {
		chainAt := lexSweep(callables, scopeStart)
		for _, m := range pattern.FindAllStringSubmatchIndex(s.mask, -1) {
			chain := chainAt(m[2])
			if len(chain) == 0 {
				continue
			}
			binding := s.mask[m[2]:m[3]]
			if lang == "javascript" || lang == "typescript" {
				binding = lexBindingTargets(binding)
			}
			owner := chain[len(chain)-1]
			for _, word := range lexIdentifier.FindAllString(binding, -1) {
				// Only the declaration itself may bind this name. Any
				// parameter, second declaration or other local wins a veto.
				if helper := declarations[m[3]]; helper != nil && helper.name == word && !owner.locals[word] {
					if owner.helpers == nil {
						owner.helpers = map[string]*lexDecl{}
					}
					owner.helpers[word] = helper
				} else {
					delete(owner.helpers, word)
				}
				owner.locals[word] = true
			}
		}
	}
}

// lexParamNames returns the names one parameter binds: the pattern before a
// type annotation or default value (Java: the last identifier).
func lexParamNames(lang, param string) []string {
	param = strings.TrimSpace(param)
	if lang == "java" {
		words := lexIdentifier.FindAllString(strings.Split(param, "=")[0], -1)
		if len(words) == 0 {
			return nil
		}
		return words[len(words)-1:]
	}
	if i := strings.IndexByte(param, '='); i >= 0 {
		param = param[:i]
	}
	if i := strings.IndexByte(param, ':'); i >= 0 && !strings.HasPrefix(strings.TrimLeft(param, "*.&"), "{") && !strings.HasPrefix(strings.TrimLeft(param, "*.&"), "[") {
		param = param[:i]
	}
	var names []string
	for _, word := range lexIdentifier.FindAllString(param, -1) {
		if word != "mut" && word != "ref" && word != "self" {
			names = append(names, word)
		}
	}
	return names
}

// lexBound reports a name bound by any function in the chain.
func lexBound(chain []*lexDecl, name string) bool {
	for _, d := range chain {
		if d.locals[name] {
			return true
		}
	}
	return false
}

// jsParameterDefault locates an assignment outside destructuring and
// type literals. An arrow inside a function type is not a default.
func jsParameterDefault(param string) int {
	depth := 0
	for i := 0; i < len(param); i++ {
		switch param[i] {
		case '[', '{', '(':
			depth++
		case ']', '}', ')':
			depth--
		case '=':
			if depth == 0 && i+1 < len(param) && param[i+1] != '>' {
				return i
			}
		}
	}
	return -1
}

// lexBindingTargets keeps the binding side of `a = 1, { b, c: d } = o`.
func lexBindingTargets(text string) string {
	var targets []string
	for _, part := range splitTopLevel(text) {
		// Stop at the initializer, loop iterable or type annotation. Keep
		// nested destructuring intact, including defaults in the pattern.
		pattern := jsBindingPattern(part)
		targets = append(targets, pattern)
		if end := len(pattern); end < len(part) && part[end] != '=' && part[end] != ':' {
			break // the rest of a for-in/of line belongs to the iterable and body
		}
	}
	return strings.Join(targets, ",")
}

func jsBindingPattern(part string) string {
	depth := 0
	for i := 0; i < len(part); i++ {
		switch part[i] {
		case '[', '{', '(':
			depth++
		case ']', '}', ')':
			if depth == 0 {
				return part[:i]
			}
			depth--
		case '=', ':':
			if depth == 0 {
				return part[:i]
			}
		case 'i', 'o':
			// "of" and "in" are operators only after a complete pattern.
			if depth == 0 && i > 0 && !lexIdentByte(part[i-1], true) && i+2 < len(part) &&
				(part[i:i+2] == "of" || part[i:i+2] == "in") && !lexIdentByte(part[i+2], true) &&
				strings.TrimSpace(part[:i]) != "" {
				return part[:i]
			}
		}
	}
	return part
}
