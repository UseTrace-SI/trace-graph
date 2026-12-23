//go:build !treesitter

package graph

import (
	"go/ast"
	"go/parser"
	"go/scanner"
	"go/token"
	"strconv"
	"strings"
)

// goCallSite is one call observed in a function body. The per-file analyzer
// stores it as a relation; the package-wide type pass enumerates the same
// sites from the same bytes and derives the identical relation ID to attach a
// type-checked target.
type goCallSite struct {
	call   *ast.CallExpr
	fun    ast.Expr // *ast.Ident or *ast.SelectorExpr naming the callee
	callee string
	// stored is set for a call inside a closure that the function only keeps
	// for later: something else decides whether it ever runs.
	stored bool
}

// goCallee strips parentheses and explicit instantiation (F[int],
// pkg.F[K, V]) from a call's function expression. Calls of other
// expressions (closures, call results) have no static name.
func goCallee(expr ast.Expr) (ast.Expr, string) {
	for depth := 0; depth < receiverEvidenceDepth; depth++ {
		switch x := expr.(type) {
		case *ast.ParenExpr:
			expr = x.X
		case *ast.IndexExpr:
			expr = x.X
		case *ast.IndexListExpr:
			expr = x.X
		case *ast.Ident:
			return x, x.Name
		case *ast.SelectorExpr:
			return x, x.Sel.Name
		default:
			return nil, ""
		}
	}
	return nil, ""
}

// goCallSites lists the calls in a function body or initializer in source
// order, including the calls inside closures. A closure has no declaration
// of its own: it runs on behalf of the function that creates it (deferred,
// started as a goroutine, or passed as a callback), so its calls are
// attributed to the enclosing declaration. Dropping them used to leave
// functions called only from closures without callers.
func goCallSites(body ast.Node) []goCallSite {
	var sites []goCallSite
	kept := map[*ast.FuncLit]bool{}
	var inspect func(root ast.Node, stored bool)
	inspect = func(root ast.Node, stored bool) {
		ast.Inspect(root, func(node ast.Node) bool {
			goStoredClosures(node, kept)
			if closure, ok := node.(*ast.FuncLit); ok && node != root && kept[closure] && !stored {
				inspect(closure, true)
				return false
			}
			call, ok := node.(*ast.CallExpr)
			if !ok {
				return true
			}
			if fun, name := goCallee(call.Fun); fun != nil {
				sites = append(sites, goCallSite{call: call, fun: fun, callee: name, stored: stored})
			}
			return true
		})
	}
	inspect(body, false)
	return sites
}

// storedCall marks the call recorded last as one inside a closure that its
// function only keeps for later.
func (b *fileBatch) storedCall() {
	if n := len(b.rows); b.err == nil && n > 0 && b.rows[n-1].kind == observeRelation {
		b.rows[n-1].stored = true
	}
}

// storedFunctionLines lists the bodies of the closures in a Go file that
// something only hands on. Other languages keep their functions by name.
func storedFunctionLines(file string, source []byte) []LineRange {
	if !strings.HasSuffix(file, ".go") {
		return nil
	}
	fset := token.NewFileSet()
	parsed, err := parser.ParseFile(fset, file, source, parser.SkipObjectResolution)
	if parsed == nil || err != nil {
		return nil
	}
	kept := map[*ast.FuncLit]bool{}
	ast.Inspect(parsed, func(node ast.Node) bool {
		goStoredClosures(node, kept)
		return true
	})
	var out []LineRange
	line := func(pos token.Pos) int { return fset.PositionFor(pos, false).Line }
	for closure := range kept {
		first, last := line(closure.Body.Lbrace), line(closure.Body.Rbrace)
		if last-first > 1 {
			first, last = first+1, last-1 // the braces' lines belong to the code around it
		}
		out = append(out, LineRange{first, last})
	}
	return out
}

// goStoredClosures notes the closures that a node keeps instead of running:
// in a struct, slice or map, in a field or element, as a result, or as an
// HTTP handler. A closure passed to any other call counts as run by it.
func goStoredClosures(node ast.Node, kept map[*ast.FuncLit]bool) {
	keep := func(expr ast.Expr) {
		for {
			paren, ok := expr.(*ast.ParenExpr)
			if !ok {
				break
			}
			expr = paren.X
		}
		if closure, ok := expr.(*ast.FuncLit); ok {
			kept[closure] = true
		}
	}
	switch x := node.(type) {
	case *ast.CompositeLit:
		for _, element := range x.Elts {
			if pair, ok := element.(*ast.KeyValueExpr); ok {
				element = pair.Value
			}
			keep(element)
		}
	case *ast.ReturnStmt:
		for _, result := range x.Results {
			keep(result)
		}
	case *ast.AssignStmt:
		if len(x.Lhs) == len(x.Rhs) {
			for i, target := range x.Lhs {
				if _, local := target.(*ast.Ident); !local {
					keep(x.Rhs[i])
				}
			}
		}
	case *ast.CallExpr:
		fun, name := goCallee(x.Fun)
		if fun == nil || len(x.Args) == 0 {
			return
		}
		_, _, _, route := goRoute(goCallSite{call: x, fun: fun, callee: name})
		if route || name == "HandlerFunc" || name == "HandleFunc" {
			keep(x.Args[len(x.Args)-1])
		}
	}
}

var goRouteVerbs = map[string]string{
	"HandleFunc": "*", "Handle": "*", "Any": "*",
	"Get": "GET", "Post": "POST", "Put": "PUT", "Delete": "DELETE", "Patch": "PATCH", "Head": "HEAD", "Options": "OPTIONS",
	"GET": "GET", "POST": "POST", "PUT": "PUT", "DELETE": "DELETE", "PATCH": "PATCH", "HEAD": "HEAD", "OPTIONS": "OPTIONS",
}

var goHTTPMethods = wordSet("GET HEAD POST PUT PATCH DELETE CONNECT OPTIONS TRACE")

// goRoute recognizes an HTTP route registration: net/http and gorilla
// HandleFunc/Handle (including Go 1.22 "GET /path" patterns) and chi, gin
// and echo verb methods, called on a mux, router or package with a literal
// path and a handler-shaped last argument.
func goRoute(site goCallSite) (string, string, ast.Expr, bool) {
	verb, known := goRouteVerbs[site.callee]
	if _, selector := site.fun.(*ast.SelectorExpr); !known || !selector || len(site.call.Args) < 2 {
		return "", "", nil, false
	}
	literal, ok := site.call.Args[0].(*ast.BasicLit)
	if !ok || literal.Kind != token.STRING {
		return "", "", nil, false
	}
	pattern, err := strconv.Unquote(literal.Value)
	if err != nil {
		return "", "", nil, false
	}
	if verb == "*" {
		if method, rest, found := strings.Cut(pattern, " "); found && goHTTPMethods[method] {
			verb, pattern = method, strings.TrimSpace(rest)
		}
	}
	if !strings.HasPrefix(pattern, "/") {
		return "", "", nil, false
	}
	handler := site.call.Args[len(site.call.Args)-1]
	for depth := 0; depth < receiverEvidenceDepth; depth++ {
		if paren, ok := handler.(*ast.ParenExpr); ok {
			handler = paren.X
		}
	}
	switch handler.(type) {
	case *ast.Ident, *ast.SelectorExpr, *ast.FuncLit, *ast.CallExpr, *ast.UnaryExpr, *ast.CompositeLit:
		return verb, pattern, handler, true
	}
	return "", "", nil, false
}

// goHandlerName names a route's handler; inline handlers have no name.
func goHandlerName(handler ast.Expr) string {
	switch h := handler.(type) {
	case *ast.Ident:
		return h.Name
	case *ast.SelectorExpr:
		return h.Sel.Name
	}
	return "(inline)"
}

func goRouteRelationID(fromID string, line, column int) string {
	return fromID + "->route:" + strconv.Itoa(line) + ":" + strconv.Itoa(column)
}

// goInitializer is a package-level variable declaration with initial values.
// Its calls run during package initialization and are attributed to the
// declared variable: the paired name of a one-to-one declaration, or the
// first non-blank name of a multi-value one. name is nil when every
// attributed name is blank (var _ = register()).
type goInitializer struct {
	name   *ast.Ident
	values []ast.Expr
}

func goInitializers(file *ast.File) []goInitializer {
	var out []goInitializer
	for _, decl := range file.Decls {
		gen, ok := decl.(*ast.GenDecl)
		if !ok || gen.Tok != token.VAR {
			continue
		}
		for _, spec := range gen.Specs {
			vs, ok := spec.(*ast.ValueSpec)
			if !ok || len(vs.Values) == 0 {
				continue
			}
			if len(vs.Values) == len(vs.Names) {
				for i, value := range vs.Values {
					out = append(out, goInitializer{name: goNamed(vs.Names[i]), values: []ast.Expr{value}})
				}
				continue
			}
			var name *ast.Ident
			for _, candidate := range vs.Names {
				if name = goNamed(candidate); name != nil {
					break
				}
			}
			out = append(out, goInitializer{name: name, values: vs.Values})
		}
	}
	return out
}

func goNamed(name *ast.Ident) *ast.Ident {
	if name == nil || name.Name == "_" {
		return nil
	}
	return name
}

// goBlankInitializer is the unscoped relation base of calls made by blank
// package-level initializers of a file (and of directive references). Such
// relations have no source symbol and the source name "(init)"; they keep
// their targets reachable.
func goBlankInitializer(rel string) string { return rel + ":_" }

// goInitializerSource returns the source symbol ID (empty for blank
// initializers), the relation ID base and the source name of an initializer.
func goInitializerSource(rel string, init goInitializer, line func(token.Pos) int) (fromID, base, fromName string) {
	if init.name == nil {
		return "", goBlankInitializer(rel), "(init)"
	}
	id := goSymbolID(rel, init.name.Name, line(init.name.Pos()))
	return id, id, init.name.Name
}

// goValueReference is an identifier or selector used as a value (passed,
// assigned, returned, stored or sent) that may name a function.
type goValueReference struct {
	expr ast.Expr // *ast.Ident or *ast.SelectorExpr
	name string
}

// goValueReferences lists the function-shaped values in a body or
// initializer: arguments, assigned and returned values, composite literal
// elements, sent values and variable initial values that are a plain or
// package-qualified name. Uses as callees are calls, not references.
func goValueReferences(root ast.Node) []goValueReference {
	var refs []goValueReference
	add := func(expr ast.Expr) {
		for depth := 0; depth < receiverEvidenceDepth; depth++ {
			switch x := expr.(type) {
			case *ast.ParenExpr:
				expr = x.X
				continue
			case *ast.IndexExpr: // explicit instantiation F[int]
				expr = x.X
				continue
			case *ast.IndexListExpr:
				expr = x.X
				continue
			case *ast.Ident:
				if x.Name != "_" {
					refs = append(refs, goValueReference{expr: x, name: x.Name})
				}
			case *ast.SelectorExpr:
				refs = append(refs, goValueReference{expr: x, name: x.Sel.Name})
			}
			return
		}
	}
	addAll := func(exprs []ast.Expr) {
		for _, expr := range exprs {
			add(expr)
		}
	}
	if expr, ok := root.(ast.Expr); ok {
		add(expr)
	}
	ast.Inspect(root, func(node ast.Node) bool {
		switch x := node.(type) {
		case *ast.CallExpr:
			addAll(x.Args)
		case *ast.AssignStmt:
			addAll(x.Rhs)
		case *ast.ReturnStmt:
			addAll(x.Results)
		case *ast.CompositeLit:
			for _, elt := range x.Elts {
				if kv, ok := elt.(*ast.KeyValueExpr); ok {
					add(kv.Value)
					continue
				}
				add(elt)
			}
		case *ast.SendStmt:
			add(x.Value)
		case *ast.ValueSpec:
			addAll(x.Values)
		}
		return true
	})
	return refs
}

// goReferenceRelationID is the unscoped identity of the references from one
// source to one name and hint. A function body references a name once,
// however often it uses it.
func goReferenceRelationID(base, name, hint string) string {
	return base + "=>" + name + "@" + hint
}

// goDirective is a function a file exposes to code that does not call it
// through Go: //export (cgo) on a function declaration, or the local name of
// //go:linkname.
type goDirective struct {
	name string
	pos  token.Pos
}

// goInterfaceMethods lists the unexported methods that the file's interfaces
// declare, unnamed ones and type constraints included. Exported methods can
// satisfy interfaces of other modules, so their names say nothing.
func goInterfaceMethods(file *ast.File) []*ast.Ident {
	var names []*ast.Ident
	seen := map[string]bool{}
	ast.Inspect(file, func(node ast.Node) bool {
		if declared, ok := node.(*ast.InterfaceType); ok {
			for _, method := range declared.Methods.List {
				for _, name := range method.Names {
					if !name.IsExported() && name.Name != "_" && !seen[name.Name] {
						seen[name.Name] = true
						names = append(names, name)
					}
				}
			}
		}
		return true
	})
	return names
}

type goUnparsedName struct {
	name string
	line int
}

// goUnparsedNames lists the names in a Go file that does not parse, each once
// and without those that only declare a function or method.
func goUnparsedNames(src []byte) []goUnparsedName {
	fset := token.NewFileSet()
	file := fset.AddFile("", -1, len(src))
	var scan scanner.Scanner
	scan.Init(file, src, func(token.Position, string) {}, 0)
	var names []goUnparsedName
	seen := map[string]bool{}
	// declares is true where the name of a declared function can follow:
	// after "func" and after the receiver behind it.
	declares, receiver, depth := false, false, 0
	for {
		pos, tok, lit := scan.Scan()
		switch {
		case tok == token.EOF:
			return names
		case tok == token.FUNC:
			declares, receiver, depth = true, false, 0
			continue
		case declares && tok == token.LPAREN:
			declares, receiver, depth = false, true, 1
			continue
		case receiver && tok == token.LPAREN:
			depth++
		case receiver && tok == token.RPAREN:
			if depth--; depth == 0 {
				declares, receiver = true, false
				continue
			}
		case tok == token.IDENT && !declares && lit != "_" && !seen[lit]:
			seen[lit] = true
			names = append(names, goUnparsedName{lit, file.PositionFor(pos, false).Line})
		}
		declares = false
	}
}

func goDirectiveNames(file *ast.File) []goDirective {
	var names []goDirective
	for _, decl := range file.Decls {
		fn, ok := decl.(*ast.FuncDecl)
		if !ok || fn.Recv != nil || fn.Doc == nil {
			continue
		}
		for _, comment := range fn.Doc.List {
			if strings.HasPrefix(comment.Text, "//export ") {
				names = append(names, goDirective{name: fn.Name.Name, pos: comment.Pos()})
				break
			}
		}
	}
	for _, group := range file.Comments {
		for _, comment := range group.List {
			rest, ok := strings.CutPrefix(comment.Text, "//go:linkname ")
			if fields := strings.Fields(rest); ok && len(fields) >= 1 {
				names = append(names, goDirective{name: fields[0], pos: comment.Pos()})
			}
		}
	}
	return names
}
