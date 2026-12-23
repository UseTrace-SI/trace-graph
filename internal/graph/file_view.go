package graph

import (
	"cmp"
	"slices"
	"strings"
)

// fileView is one version of a source file: its declarations, and its code
// without comments.
type fileView struct {
	file     string
	declared []*graphSymbol // in line order
	starts   map[*graphSymbol]int
	lines    []string       // empty where there is no code
	owners   []*graphSymbol // by line; nil outside every declaration
	stored   []LineRange    // functions that their creator only hands on
}

func viewSource(file string, source []byte, declared []*graphSymbol) *fileView {
	text := string(source)
	raw := strings.Split(text, "\n")
	v := &fileView{file: file, declared: declared, starts: map[*graphSymbol]int{}, lines: strings.Split(maskSource(languageOf(file), text, true), "\n"), stored: storedFunctionLines(file, source)}
	for i := range v.lines {
		v.lines[i] = strings.TrimRight(v.lines[i], " \t\r")
		if strings.HasPrefix(raw[i], "//go:") && strings.HasSuffix(file, ".go") {
			v.lines[i] = strings.TrimSpace(raw[i]) // a directive changes what is built
		}
	}
	for _, s := range declared {
		v.starts[s] = v.start(s, raw)
	}
	// Paint the largest declarations first, so that the innermost one stays.
	order := slices.Clone(declared)
	slices.SortStableFunc(order, func(a, b *graphSymbol) int { return cmp.Compare(b.EndLine-v.starts[b], a.EndLine-v.starts[a]) })
	v.owners = make([]*graphSymbol, len(v.lines))
	for _, s := range order {
		for line := v.starts[s]; line <= min(s.EndLine, len(v.lines)); line++ {
			v.owners[line-1] = s
		}
	}
	return v
}

// maxDecoratorLines bounds how far above a declaration its decorators start.
const maxDecoratorLines = 40

// start is the first line of a declaration together with the decorators,
// attributes and directives above it.
func (v *fileView) start(s *graphSymbol, raw []string) int {
	first, statement := s.Line, false
	for line := s.Line - 1; line > 0 && line <= len(v.lines) && line > s.Line-maxDecoratorLines; line-- {
		text := strings.TrimSpace(v.lines[line-1])
		if strings.HasSuffix(text, ";") || strings.HasSuffix(text, "}") || (statement && strings.TrimSpace(raw[line-1]) == "") || v.inSibling(line, s) {
			break
		}
		switch {
		case strings.HasPrefix(text, "@"), strings.HasPrefix(text, "#["), strings.HasPrefix(text, "//go:"):
			first, statement = line, false
		case text != "":
			statement = true // it may continue a decorator that starts higher up
		}
	}
	return first
}

// inSibling reports that a line belongs to a declaration that ends before s.
func (v *fileView) inSibling(line int, s *graphSymbol) bool {
	for _, d := range v.declared {
		if d.Line > line {
			return false
		}
		if d.EndLine >= line && d.EndLine < s.Line {
			return true
		}
	}
	return false
}

func (v *fileView) isCode(line int) bool {
	return line >= 1 && line <= len(v.lines) && v.lines[line-1] != ""
}

// owner is the declaration a line belongs to: the innermost one around it,
// or the one that a decorator above it applies to.
func (v *fileView) owner(line int) *graphSymbol {
	if line < 1 || line > len(v.owners) {
		return nil
	}
	return v.owners[line-1]
}

// code is a declaration's own code: no comments or blank lines, and nothing
// of the declarations inside it.
func (v *fileView) code(s *graphSymbol) string {
	var b strings.Builder
	for line := v.starts[s]; line <= min(s.EndLine, len(v.lines)); line++ {
		if v.owners[line-1] == s && v.lines[line-1] != "" {
			b.WriteString(v.lines[line-1])
			b.WriteByte('\n')
		}
	}
	return b.String()
}

// counterpart finds the declaration with the name and kind that another
// version's has, the nearest one if there are several.
func (v *fileView) counterpart(other *graphSymbol, near int) *graphSymbol {
	var best *graphSymbol
	distance := 0
	for _, s := range v.declared {
		if s.Kind != other.Kind || s.qualified() != other.qualified() {
			continue
		}
		away := max(0, s.Line-near, near-s.EndLine)
		if best == nil || away < distance {
			best, distance = s, away
		}
	}
	return best
}

// onlyHandsOn reports a line inside a function that the declaration around
// it stores, returns or registers without running it.
func (v *fileView) onlyHandsOn(line int) bool {
	return slices.ContainsFunc(v.stored, func(r LineRange) bool { return r.Start <= line && line <= r.End })
}

// mergeLines sorts line ranges and joins those that touch.
func mergeLines(ranges []LineRange) []LineRange {
	slices.SortFunc(ranges, func(a, b LineRange) int { return cmp.Or(cmp.Compare(a.Start, b.Start), cmp.Compare(a.End, b.End)) })
	out := []LineRange{}
	for _, r := range ranges {
		if n := len(out); n > 0 && r.Start <= out[n-1].End+1 {
			out[n-1].End = max(out[n-1].End, r.End)
			continue
		}
		out = append(out, r)
	}
	return out
}

// declarationsIn reads the declarations of one source without an index.
func declarationsIn(file string, source []byte) ([]*graphSymbol, error) {
	module := ""
	batch := &fileBatch{rel: file, moduleOverride: &module}
	if _, err := analyzeContained("", file, file, source, batch); err != nil {
		return nil, err
	}
	var out []*graphSymbol
	known := map[string]*graphSymbol{}
	for _, row := range batch.rows {
		switch row.kind {
		case observeSymbol:
			s := &graphSymbol{ID: row.id, File: file, Name: row.name, Kind: row.symbolKind, Line: row.line, EndLine: row.line, namespace: row.namespace}
			s.setContainer()
			known[row.id] = s
			out = append(out, s)
		case observeContent:
			if s := known[row.id]; s != nil {
				s.EndLine = max(s.Line, row.endLine)
			}
		case observeReceiver:
			if s := known[row.id]; s != nil {
				s.container = row.receiver
			}
		}
	}
	slices.SortStableFunc(out, func(a, b *graphSymbol) int { return cmp.Compare(a.Line, b.Line) })
	return out, nil
}
