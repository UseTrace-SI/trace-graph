package graph

import "strings"

type Analysis struct {
	Analyzer      string   `json:"analyzer"`
	Languages     []string `json:"languages"`
	Relationships string   `json:"relationships"`
	Limitations   []string `json:"limitations"`
}

func Capabilities() Analysis {
	if strings.HasPrefix(analyzerVersion, "treesitter") {
		return Analysis{Analyzer: analyzerVersion, Languages: supportedLanguages(), Relationships: "observed calls with explicit source identities, targets unresolved; TypeScript/JavaScript, Python, Rust and Java imports and HTTP routes resolved to repository module files", Limitations: []string{
			"Call targets are not type-checked; dynamic dispatch remains unresolved.",
			"Imports and routes come from the shared lexical extractor; Tree-sitter symbols are not import or handler targets, except decorated Python route functions.",
			"TypeScript and JavaScript module imports use explicit local tsconfig paths, with dependency package resolution outside the index.",
			"Persistent indexing follows the current checkout; explicit commit comparisons are ephemeral.",
		}}
	}
	return Analysis{Analyzer: analyzerVersion, Languages: supportedLanguages(), Relationships: "Go calls resolved by package-wide go/types checking of the repository's modules (variable and factory-return types, cross-file and import aliases, promoted methods), with syntax evidence where types are unknown; implements and interface dispatch edges; TypeScript/JavaScript, Python, Rust and Java imports, calls, HTTP routes and extends/implements resolved across files from explicit imports and unique declarations; other calls unresolved", Limitations: []string{
		"TypeScript/JavaScript, Python, Rust and Java use declaration-aware lexical analysis of masked source, not a type checker; other non-Go languages use lexical inventory.",
		"Go type checking loads local modules only, selected by relative use paths if a root go.work exists. Standard-library and dependency types are unknown. Versions and replacements are ignored.",
		"Go files are matched for the host platform without cgo; other build variants, duplicate declarations and checkouts over 32 MiB of Go keep syntax evidence.",
		"Interface, function-value and object-method calls stay unresolved (possible Go implementations are separate dispatch edges). Go calls inside closures belong to the enclosing function, and calls in package-level variable initializers to the variable.",
		"Lexical calls resolve only through same-file declarations, explicit repository imports and static members; parameters, locals and reassigned bindings never resolve. TypeScript and JavaScript imports support explicit local tsconfig path mappings.",
		"JavaScript and TypeScript follow explicit re-exports, namespace forwards and single-statement export-star wrappers up to 16 hops. Mixed wildcard exports require a unique source and complete public names for all sources. A nested function must be unique in its enclosing function and visible in its declaring block. Type-only bindings, competing wildcard exports, computed defaults and dependency packages stay unresolved.",
		"Routes are literal paths in Express/Hono, net/http/chi/gin/echo and FastAPI/Flask registrations; inline handlers resolve only when they delegate to a single call.",
		"Persistent indexing follows the current checkout; explicit commit comparisons are ephemeral.",
	}}
}

// LanguageSupport states how deeply one language is analyzed by this build.
type LanguageSupport struct {
	Name string `json:"name"`
	// Analysis names the extractor: "go/ast" (the Go parser), "lexical"
	// (declaration-aware scanning of masked source), "patterns" (line
	// patterns that find common declaration forms only) or "tree-sitter".
	Analysis string `json:"analysis"`
	// Symbols reports that declarations are indexed.
	Symbols bool `json:"symbols"`
	// Calls reports that call sites are recorded as relationships.
	Calls bool `json:"calls"`
	// CallTargets is how call targets are resolved: "types" (package-wide
	// type checking), "lexical" (imports and unique declarations) or "none".
	CallTargets string `json:"call_targets"`
}

// Languages lists every supported language in name order.
func Languages() []LanguageSupport {
	names := supportedLanguages()
	out := make([]LanguageSupport, 0, len(names))
	for _, name := range names {
		analysis, calls, targets := languageDepth(name)
		out = append(out, LanguageSupport{Name: name, Analysis: analysis, Symbols: true, Calls: calls, CallTargets: targets})
	}
	return out
}

// FileLanguage returns the analysis depth of the language a repository
// path is indexed as, and false for paths this build does not index.
func FileLanguage(rel string) (LanguageSupport, bool) {
	name := languageOf(rel)
	if name == "" {
		return LanguageSupport{}, false
	}
	analysis, calls, targets := languageDepth(name)
	return LanguageSupport{Name: name, Analysis: analysis, Symbols: true, Calls: calls, CallTargets: targets}, true
}
