//go:build !treesitter

package graph

import "strings"

// Record exact flat object and array binding names. Only expressions to
// the right of a default assignment are executable. A property key, a
// type annotation and the pattern itself are not call sites.
func jsDestructuredParameter(s *lexSource, at int, param string) ([]string, [][2]int, bool) {
	start := s.skipSpace(at)
	end := at + len(param)
	if start >= end || (s.mask[start] != '{' && s.mask[start] != '[') {
		return nil, nil, false
	}
	close := s.matching(start, lexStatementLimit)
	if close <= start || close > end {
		return nil, nil, false
	}
	var names []string
	var defaults [][2]int
	cursor := start + 1
	for _, part := range splitTopLevel(s.mask[cursor : close-1]) {
		next := cursor + len(part) + 1
		if eq := jsParameterDefault(part); eq >= 0 {
			defaults = append(defaults, [2]int{cursor + eq, next - 1})
			part = part[:eq]
		}
		cursor = next
		field := strings.TrimSpace(part)
		if field == "" {
			continue
		}
		if key, value, alias := strings.Cut(field, ":"); alias {
			if s.mask[start] != '{' || !validLexIdent(strings.TrimSpace(key)) {
				return nil, nil, false
			}
			field = strings.TrimSpace(value)
		}
		name := strings.TrimSpace(strings.TrimPrefix(field, "..."))
		if !validLexIdent(name) {
			return nil, nil, false
		}
		names = append(names, name)
	}
	if eq := jsParameterDefault(param); eq >= 0 {
		defaults = append(defaults, [2]int{at + eq, end})
	}
	return names, defaults, true
}

// Only use proved parameter bindings to dismiss a potential assignment.
// In particular a property renamed during destructuring does not bind the
// original key. Computed or nested patterns stay conservative.
func jsSimpleParameters(s *lexSource, d *lexDecl) map[string]bool {
	begin, ok := s.punctAt(d.paramStart, "(")
	if !ok || begin > d.bodyStart {
		return nil
	}
	end := s.matching(begin-1, lexStatementLimit)
	if end < begin || end > d.bodyStart || strings.ContainsAny(s.mask[begin:end], "<>") {
		return nil
	}
	names := map[string]bool{}
	at := begin
	for _, param := range splitTopLevel(s.mask[begin : end-1]) {
		if fields, _, ok := jsDestructuredParameter(s, at, param); ok {
			for _, field := range fields {
				names[field] = true
			}
		} else if name := strings.TrimSpace(param); validLexIdent(name) {
			names[name] = true
		}
		at += len(param) + 1
	}
	return names
}
