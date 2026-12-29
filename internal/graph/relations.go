package graph

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"fmt"
	"strconv"
	"strings"
	"unicode/utf8"
)

func scopedID(repo, id string) string { return fmt.Sprintf("%x:%s", sha256.Sum256([]byte(repo)), id) }

// ScopedID returns the stored identity of a repository-relative symbol or
// relation ID: the SHA-256 of the canonical repository path, a colon and the
// ID. Stored IDs stay unique across repositories sharing one database.
func ScopedID(repo, id string) string { return scopedID(repo, id) }

// UnscopedID strips the repository hash of a stored ID. Output scoped to one
// repository shows IDs this way; ScopedID restores them.
func UnscopedID(id string) string {
	if len(id) > 65 && id[64] == ':' {
		for i := 0; i < 64; i++ {
			if c := id[i]; (c < '0' || c > '9') && (c < 'a' || c > 'f') {
				return id
			}
		}
		return id[65:]
	}
	return id
}

// goSymbolID is the unscoped identity of a declaration at a physical line.
func goSymbolID(rel, name string, line int) string {
	return rel + ":" + name + ":" + strconv.Itoa(line)
}

// goMethodValueHint marks reference edges derived by the Go type pass
// (methods used as values); they are rebuilt with every pass like dispatch
// edges.
const goMethodValueHint = "method-value"

// GoInterfaceMethodHint marks the unexported methods that an interface of a
// Go file declares. A method of that name can be required without a call.
const GoInterfaceMethodHint = "interface-method"

// GoUnparsedHint marks the names used in a Go file with a syntax error. Such
// a file gives no calls, but what it names may be in use.
const GoUnparsedHint = "unparsed"

// goPackageValueHint marks the uses of package-level variables and constants
// that the Go type pass found. They are rebuilt with every pass too.
const goPackageValueHint = "package-value"

// goRelationID is the unscoped identity of a call relation.
func goRelationID(fromID, callee string, line, column int) string {
	return fromID + "->" + callee + ":" + strconv.Itoa(line) + ":" + strconv.Itoa(column)
}

// Resolve unique package functions and explicitly declared local receiver
// methods. Dynamic dispatch and ambiguous names remain unresolved observations.
func resolveCalls(ctx context.Context, tx *sql.Tx, repo string) error {
	_, err := tx.ExecContext(ctx, `UPDATE relation_targets AS t SET to_id=(
 SELECT min(s.id) FROM symbols s JOIN symbol_scopes scope ON scope.symbol_id=s.id JOIN relations r ON r.id=t.relation_id LEFT JOIN symbol_receivers receiver ON receiver.symbol_id=s.id
 WHERE s.repo=? AND s.name=r.to_symbol AND (
 (s.kind='func' AND t.hint='identifier' AND scope.namespace=t.namespace) OR
 (s.kind='func' AND substr(t.hint,1,8)='package:' AND substr(scope.namespace,1,instr(scope.namespace,'|')-1)=substr(t.hint,9)) OR
 (s.kind='method' AND substr(t.hint,1,9)='receiver:' AND scope.namespace=t.namespace AND receiver.receiver=substr(t.hint,10)))
 HAVING count(*)=1),resolution='unresolved' WHERE relation_id IN (SELECT id FROM relations WHERE repo=?)`, repo, repo)
	if err != nil {
		return err
	}
	_, err = tx.ExecContext(ctx, "UPDATE relation_targets SET resolution='lexical' WHERE to_id IS NOT NULL AND relation_id IN (SELECT id FROM relations WHERE repo=?)", repo)
	return err
}

func stripLineComment(line string) string {
	inQuote := false
	for i := 0; i < len(line); i++ {
		if line[i] == '"' {
			inQuote = !inQuote
		} else if !inQuote && line[i] == '/' && i+1 < len(line) && line[i+1] == '/' {
			return line[:i]
		}
	}
	return line
}

func moduleFromText(data []byte) string {
	for _, line := range strings.Split(string(data), "\n") {
		line = stripLineComment(line)
		fields := strings.Fields(line)
		if len(fields) == 2 && fields[0] == "module" {
			return strings.Trim(fields[1], `"`)
		}
	}
	return ""
}

// rustCharLiteral reports the byte length of a Rust character literal starting
// at the single quote b[i]. Lifetimes and loop labels ('a, 'static, 'outer:)
// are not literals: treating their quote as an opening delimiter used to mask
// every following line up to the next quote, hiding later declarations.
func rustCharLiteral(b []byte, i int) int {
	if i+1 >= len(b) {
		return 0
	}
	if b[i+1] == '\\' {
		// '\n', '\'', '\x7f', '\u{10FFFF}': bounded escape forms.
		for j := i + 3; j < len(b) && j <= i+12; j++ {
			if b[j] == '\'' {
				return j - i + 1
			}
			if b[j] == '\n' {
				return 0
			}
		}
		return 0
	}
	_, width := utf8.DecodeRune(b[i+1:])
	if b[i+1] != '\n' && i+1+width < len(b) && b[i+1+width] == '\'' {
		return width + 2
	}
	return 0
}

// Comment syntax by language. Python's // is floor division and a
// JavaScript or Rust # starts a private member or an attribute, so treating
// both forms as comments everywhere blanked the rest of such lines. Other
// languages keep both forms.
var (
	hashCommentOnly  = wordSetShared("python ruby bash zsh r perl elixir yaml julia")
	slashCommentOnly = wordSetShared("go javascript typescript rust java c cpp csharp kotlin swift scala dart groovy zig protobuf objectivec cue")
)

func wordSetShared(words string) map[string]bool {
	set := map[string]bool{}
	for _, word := range strings.Fields(words) {
		set[word] = true
	}
	return set
}

// maskSource masks comments and, unless keepStrings, string literals. Kept
// literals are still skipped, so comment markers inside them stay code.
func maskSource(lang, src string, keepStrings bool) string {
	out, _ := maskSpans(lang, src, keepStrings, false)
	return out
}

// regexPrecedes lists the last significant characters after which a
// JavaScript '/' starts a regular expression literal rather than a division.
const regexPrecedes = "(,=:[!&|?{};+-*%<>~^"

var regexKeywords = wordSetShared("return typeof instanceof in of new delete void throw case do else yield await")

// maskSpans also records each terminated string literal's span (start offset
// to end offset) when record is set. JavaScript and TypeScript regular
// expression literals are masked like strings: a quote inside /'/ used to
// open a "string" that inverted the masking of the rest of the file.
func maskSpans(lang, src string, keepStrings, record bool) (string, map[int]int) {
	return scanSpans(lang, src, keepStrings, record, false)
}

// When expressions is set, expose executable template substitutions to the
// call pass. Record only outer literals, so declarations, imports and route
// strings can continue to treat the entire template as a single operand.
func scanSpans(lang, src string, keepStrings, record, expressions bool) (string, map[int]int) {
	b := []byte(src)
	out := append([]byte(nil), b...)
	var spans map[int]int
	if record {
		spans = map[int]int{}
	}
	comment := func(i int) {
		if out[i] != '\n' && out[i] != '\r' {
			out[i] = ' '
		}
	}
	literal := comment
	if keepStrings {
		literal = func(int) {}
	}
	hashComments, slashComments := !slashCommentOnly[lang], !hashCommentOnly[lang]
	regexes := lang == "javascript" || lang == "typescript"
	expressions = expressions && regexes
	type substitution struct{ start, depth int }
	var templates []substitution
	unfinished := -1
	var prev byte        // last significant code character; 'a' after a literal
	var wordBuf [12]byte // bounded identifier buffer (longest regexKeyword is 10 bytes)
	wordLen := 0
	inWord := false
	for i := 0; i < len(b); {
		if lang == "rust" && b[i] == '\'' {
			width := rustCharLiteral(b, i)
			if width == 0 {
				i++ // lifetime or label
				continue
			}
			for j := 0; j < width; j++ {
				literal(i)
				i++
			}
			prev, wordLen, inWord = 'a', 0, false
			continue
		}
		if (hashComments && b[i] == '#') || (slashComments && b[i] == '/' && i+1 < len(b) && b[i+1] == '/') {
			for i < len(b) && b[i] != '\n' {
				comment(i)
				i++
			}
			inWord = false
			continue
		}
		if slashComments && b[i] == '/' && i+1 < len(b) && b[i+1] == '*' {
			comment(i)
			comment(i + 1)
			i += 2
			for i < len(b) {
				if b[i] == '*' && i+1 < len(b) && b[i+1] == '/' {
					comment(i)
					comment(i + 1)
					i += 2
					break
				}
				comment(i)
				i++
			}
			inWord = false
			continue
		}
		if regexes && b[i] == '/' && (prev == 0 || strings.IndexByte(regexPrecedes, prev) >= 0 || prev == '}' || (lexIdentByte(prev, true) && wordLen > 0 && wordLen <= len(wordBuf) && regexKeywords[string(wordBuf[:wordLen])])) {
			if end := regexLiteralEnd(b, i); end > 0 {
				for j := i + 1; j < end-1; j++ {
					literal(j)
				}
				i = end
				for i < len(b) && lexIdentByte(b[i], false) {
					i++ // flags
				}
				prev, wordLen, inWord = 'a', 0, false
				continue
			}
		}
		// Resume the surrounding template after a substitution. Braces
		// inside comments, regular expressions and strings never reach here.
		resume := false
		if n := len(templates); n > 0 {
			switch b[i] {
			case '{':
				templates[n-1].depth++
			case '}':
				if templates[n-1].depth == 0 {
					resume = true
				} else {
					templates[n-1].depth--
				}
			}
		}
		if resume || b[i] == '\'' || b[i] == '"' || b[i] == '`' {
			start := i
			quote := b[i]
			goRaw := lang == "go" && quote == '`'
			width := 1
			if resume {
				start, quote = templates[len(templates)-1].start, '`'
				templates = templates[:len(templates)-1]
			} else if !expressions && !goRaw && i+2 < len(b) && b[i+1] == quote && b[i+2] == quote {
				width = 3
			}
			if expressions && quote == '`' && len(templates) == 0 {
				unfinished = start
			}
			for j := 0; j < width; j++ {
				literal(i)
				i++
			}
			if resume {
				out[i-1] = ')'
			}
			prev, wordLen, inWord = 'a', 0, false
			for i < len(b) {
				if expressions && quote == '`' && b[i] == '$' && i+1 < len(b) && b[i+1] == '{' {
					templates = append(templates, substitution{start: start})
					out[i], out[i+1], prev = ' ', '(', '('
					i += 2
					break
				}
				if !goRaw && b[i] == '\\' {
					literal(i)
					i++
					if i < len(b) {
						literal(i)
						i++
					}
					continue
				}
				if b[i] == quote && (width == 1 || (i+2 < len(b) && b[i+1] == quote && b[i+2] == quote)) {
					for j := 0; j < width; j++ {
						literal(i)
						i++
					}
					if len(templates) == 0 {
						unfinished = -1
						if record {
							spans[start] = i
						}
					}
					break
				}
				literal(i)
				i++
			}
			continue
		}
		if regexes {
			c := b[i]
			if c == ' ' || c == '\t' || c == '\n' || c == '\r' {
				inWord = false
			} else {
				if lexIdentByte(c, true) {
					if !inWord {
						wordLen = 0
						inWord = true
					}
					if wordLen < len(wordBuf) {
						wordBuf[wordLen] = c
						wordLen++
					} else {
						wordLen = len(wordBuf) + 1
					}
				} else {
					wordLen = 0
					inWord = false
				}
				prev = c
			}
		}
		i++
	}
	if unfinished >= 0 {
		for j := unfinished; j < len(b); j++ {
			literal(j)
		}
	}
	return string(out), spans
}

// regexLiteralEnd returns the offset just past a regular expression literal
// starting at the '/' at i, or 0 when the line holds no closing '/' (then
// the slash is a division).
func regexLiteralEnd(b []byte, i int) int {
	class := false
	for j := i + 1; j < len(b); j++ {
		switch c := b[j]; {
		case c == '\\':
			j++
		case c == '\n' || c == '\r':
			return 0
		case class:
			if c == ']' {
				class = false
			}
		case c == '[':
			class = true
		case c == '/':
			if j == i+1 {
				return 0
			}
			return j + 1
		}
	}
	return 0
}
