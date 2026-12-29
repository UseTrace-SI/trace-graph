package graph

import (
	"regexp"
	"strings"
)

// jsExportIndex contains only modules whose explicit public names were
// all accounted for. "*" marks an additional export-star list. Even a
// constant with no graph symbol can make a wildcard import ambiguous.
type jsExportIndex map[string]map[string]bool

func (x jsExportIndex) add(path, names string) {
	if names == "" {
		return
	}
	set := make(map[string]bool)
	for _, name := range strings.Fields(names) {
		set[name] = true
	}
	x[path] = set
}

const publicIdentifier = `[a-zA-Z_$][a-zA-Z_$0-9]*`

var (
	exportToken = regexp.MustCompile(`\bexport\b`)
	exportDecl  = regexp.MustCompile(`^export\s+(?:(?:async\s+)?function(?:\s+|\s*\*\s*)|class\s+)(` + publicIdentifier + `)\s*[(<{]`)
	// Accept a single complete binding. A trailing comma, destructuring,
	// or an unbounded initializer could introduce other names.
	exportConstant = regexp.MustCompile(`^export\s+(?:const|let|var)\s+(` + publicIdentifier + `)\s*=\s*(?:0[xX][0-9A-Fa-f]+|[0-9]+)\s*;\s*$`)
	exportFrom     = regexp.MustCompile(`^export\s*(?:\*(?:\s*as\s+(` + publicIdentifier + `))?|\{\s*(` + publicIdentifier + `)(?:\s+as\s+(` + publicIdentifier + `))?\s*\})\s*from\s*(x+)\s*;?\s*$`)
)

// Keep mixed modules conservative. Every export token in masked code
// must be recognized, including statements the import scanner skipped.
// Unknown syntax disables just the wildcard inference for this file.
func jsExportNames(s *lexSource, imports []lexImport) string {
	const maxExports = 512
	if !strings.Contains(s.code, "export") {
		return ""
	}
	items := exportToken.FindAllStringIndex(s.code, maxExports+1)
	if len(items) > maxExports {
		return ""
	}
	forwards := make(map[int]lexImport)
	for _, imp := range imports {
		if imp.kind == "reexport" {
			forwards[imp.offset] = imp
		}
	}
	var names []string
	stars := 0
	for _, token := range items {
		start := token[0]
		line, _ := s.position(start)
		if strings.TrimSpace(s.code[s.lines[line-1]:start]) != "" {
			return ""
		}
		end := len(s.code)
		if line < len(s.lines) {
			end = s.lines[line] - 1
		}
		text := s.code[start:end]
		if m := exportDecl.FindStringSubmatch(text); m != nil {
			names = append(names, m[1])
			continue
		}
		if m := exportConstant.FindStringSubmatch(text); m != nil {
			names = append(names, m[1])
			continue
		}
		m := exportFrom.FindStringSubmatchIndex(text)
		imp, ok := forwards[start]
		if m == nil || !ok || s.literals[start+m[8]] != start+m[9] {
			return ""
		}
		literal := s.orig[start+m[8] : start+m[9]]
		if (literal[0] != '"' && literal[0] != '\'') || literal[1:len(literal)-1] != imp.specifier {
			return ""
		}
		name := "*"
		for _, i := range []int{2, 4, 6} {
			if m[i] >= 0 {
				name = text[m[i]:m[i+1]]
			}
		}
		if name == "*" {
			stars++
			if imp.local != "" || imp.imported != "" || stars > 16 {
				return ""
			}
		} else if name != imp.local {
			return ""
		}
		names = append(names, name)
	}
	return strings.Join(names, " ")
}

// A local import is not a public override. An explicit local export is.
// Require every source to be indexed, complete and free of further stars.
// This bounds the search and rules out cycles or hidden competing exports.
func (r *lexResolver) starProvider(file, name string) string {
	if r.exports[file][name] {
		return ""
	}
	var source string
	for _, link := range r.reexports[file]["*"] {
		target := r.jsModule(file, link.specifier)
		names := r.exports[target]
		if names == nil || names["*"] {
			return ""
		}
		if names[name] {
			if source != "" {
				return ""
			}
			source = target
		}
	}
	return source
}
