package graph

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"maps"
	"path"
	"slices"
	"strings"
	"unicode"
	"unicode/utf8"
)

const maxTSConfigBytes = 64 << 10
const maxTSConfigTotal = 4 << 20

type tsConfigReader func(string) (data []byte, present bool, err error)

type tsConfigDocument struct {
	Extends  json.RawMessage `json:"extends"`
	Compiler struct {
		BaseURL *string             `json:"baseUrl"`
		Paths   map[string][]string `json:"paths"`
	} `json:"compilerOptions"`
}

type tsPathOptions struct {
	baseURL  string
	pathsDir string
	paths    map[string][]string
	depth    int
}

type tsAliases struct {
	configByDir map[string]*tsPathOptions
	inventory   tsAliasInventory
	digest      string
}

type tsAliasInventory struct {
	files    map[string]bool
	excluded func(string) bool
	policy   []byte
}

// collectTSAliases takes the nearest tsconfig for each caller directory. A
// present but unavailable config still owns that directory, so an excluded,
// malformed or unreadable child cannot accidentally pick up a parent's alias.
func collectTSAliases(ctx context.Context, sources map[string]bool, inventory tsAliasInventory, read tsConfigReader) (tsAliases, error) {
	result := tsAliases{configByDir: map[string]*tsPathOptions{}, inventory: inventory}
	loader := tsConfigLoader{read: read, files: map[string]tsConfigRecord{}, resolved: map[string]*tsPathOptions{}}
	var nearest func(string) (*tsPathOptions, error)
	nearest = func(dir string) (*tsPathOptions, error) {
		if cached, ok := result.configByDir[dir]; ok {
			return cached, nil
		}
		if err := ctx.Err(); err != nil {
			return nil, err
		}
		name := path.Join(dir, "tsconfig.json")
		record, err := loader.config(name)
		if err != nil {
			return nil, err
		}
		var options *tsPathOptions
		switch {
		case record.present:
			options, err = loader.options(name, nil)
		case dir != ".":
			options, err = nearest(path.Dir(dir))
		}
		result.configByDir[dir] = options
		return options, err
	}
	dirs := map[string]bool{}
	for source := range sources {
		if lang := relationLanguage(source); lang == "typescript" || lang == "javascript" {
			dirs[path.Dir(source)] = true
		}
	}
	active := false
	for _, dir := range slices.Sorted(maps.Keys(dirs)) {
		options, err := nearest(dir)
		if err != nil {
			return tsAliases{}, err
		}
		active = active || (options != nil && len(options.paths) > 0)
	}
	hash := sha256.New()
	for _, name := range slices.Sorted(maps.Keys(loader.files)) {
		if record := loader.files[name]; record.present {
			fmt.Fprintf(hash, "%s\x00%x\n", name, record.digest)
		}
	}
	if len(dirs) != 0 {
		// Excluded or unindexed sources can block a lower-priority file
		// even with no paths configuration. Indexed source changes already
		// trigger resolution. Aliases can additionally target arbitrary paths.
		fmt.Fprintf(hash, "%x\n", sha256.Sum256(inventory.policy))
		var shadows []string
		for name := range inventory.files {
			if active || (!sources[name] && isTSModuleFile(name)) {
				shadows = append(shadows, name)
			}
		}
		slices.Sort(shadows)
		for _, name := range shadows {
			fmt.Fprintf(hash, "%s\x00%t\n", name, inventory.files[name])
		}
	}
	result.digest = fmt.Sprintf("%x", hash.Sum(nil))
	return result, nil
}

func isTSModuleFile(name string) bool {
	lang := relationLanguage(name)
	return lang == "typescript" || lang == "javascript" || path.Base(name) == "package.json"
}

type tsConfigRecord struct {
	document *tsConfigDocument
	present  bool
	digest   [32]byte
}

type tsConfigLoader struct {
	read     tsConfigReader
	files    map[string]tsConfigRecord
	resolved map[string]*tsPathOptions
	bytes    int
}

func (l *tsConfigLoader) config(name string) (tsConfigRecord, error) {
	if record, ok := l.files[name]; ok {
		return record, nil
	}
	if l.bytes >= maxTSConfigTotal {
		return tsConfigRecord{present: true}, nil
	}
	data, present, err := l.read(name)
	if err != nil {
		return tsConfigRecord{}, err
	}
	record := tsConfigRecord{present: present, digest: sha256.Sum256(data)}
	l.bytes += len(data)
	if len(data) > 0 && l.bytes <= maxTSConfigTotal {
		record.document = parseTSConfig(data)
	}
	l.files[name] = record
	return record, nil
}

func (l *tsConfigLoader) options(name string, chain []string) (*tsPathOptions, error) {
	if len(chain) >= 16 || slices.Contains(chain, name) {
		return nil, nil
	}
	if options := l.resolved[name]; options != nil {
		if len(chain)+options.depth <= 16 {
			return options, nil
		}
		return nil, nil
	}
	record, err := l.config(name)
	if err != nil || record.document == nil {
		return nil, err
	}
	config := record.document
	dir := path.Dir(name)
	parents, ok := tsConfigParents(config.Extends)
	if !ok {
		return nil, nil
	}
	options := tsPathOptions{depth: 1}
	for _, parent := range parents {
		if !strings.HasPrefix(parent, "./") && !strings.HasPrefix(parent, "../") {
			// A package config stays outside the repository. Explicitly
			// overriding both options makes its alias settings irrelevant.
			if strings.HasPrefix(parent, ".") || path.IsAbs(parent) || strings.ContainsAny(parent, `\:`) ||
				config.Compiler.BaseURL == nil || config.Compiler.Paths == nil {
				return nil, nil
			}
			continue
		}
		if !strings.HasSuffix(parent, ".json") {
			parent += ".json"
		}
		base, ok := tsConfigPath(dir, parent)
		if !ok {
			return nil, nil
		}
		inherited, err := l.options(base, append(chain, name))
		if err != nil || inherited == nil {
			return nil, err
		}
		if inherited.baseURL != "" {
			options.baseURL = inherited.baseURL
		}
		if inherited.paths != nil {
			options.paths, options.pathsDir = inherited.paths, inherited.pathsDir
		}
		options.depth = max(options.depth, inherited.depth+1)
	}
	if config.Compiler.BaseURL != nil {
		options.baseURL, ok = tsConfigPath(dir, *config.Compiler.BaseURL)
		if !ok {
			return nil, nil
		}
	}
	if config.Compiler.Paths != nil {
		options.paths, options.pathsDir = config.Compiler.Paths, dir
	}
	l.resolved[name] = &options
	return &options, nil
}

func tsConfigParents(data json.RawMessage) ([]string, bool) {
	if len(data) == 0 {
		return nil, true
	}
	var parent string
	if json.Unmarshal(data, &parent) == nil && parent != "" {
		return []string{parent}, true
	}
	var parents []string
	if json.Unmarshal(data, &parents) != nil || parents == nil || len(parents) > 8 || slices.Contains(parents, "") {
		return nil, false
	}
	return parents, true
}

func tsConfigPath(dir, value string) (string, bool) {
	if path.IsAbs(value) || strings.ContainsAny(value, `\:`) || strings.ContainsFunc(value, unicode.IsControl) {
		return "", false
	}
	name := path.Join(dir, value)
	if name == ".." || strings.HasPrefix(name, "../") || excludedSource(name) {
		return "", false
	}
	return name, true
}

func parseTSConfig(data []byte) *tsConfigDocument {
	data = bytes.TrimPrefix(data, []byte("\xef\xbb\xbf"))
	if !utf8.Valid(data) {
		return nil
	}
	var config *tsConfigDocument
	if err := json.Unmarshal(stripTSConfigComments(data), &config); err != nil || config == nil || len(config.Compiler.Paths) > 256 {
		return nil
	}
	for name, targets := range config.Compiler.Paths {
		if name == "" || len(name) > 512 || strings.Count(name, "*") > 1 || len(targets) == 0 || len(targets) > 16 {
			return nil
		}
		for _, target := range targets {
			if target == "" || len(target) > 512 || strings.Count(target, "*") > 1 || (strings.Contains(target, "*") && !strings.Contains(name, "*")) {
				return nil
			}
		}
	}
	return config
}

// TSConfig allows comments and trailing commas. Keep strings and escapes
// untouched and let encoding/json validate the rest of the document.
func stripTSConfigComments(data []byte) []byte {
	out := make([]byte, 0, len(data))
	inString, escaped := false, false
	for i := 0; i < len(data); i++ {
		c := data[i]
		if inString {
			out = append(out, c)
			inString = c != '"' || escaped
			escaped = c == '\\' && !escaped
			continue
		}
		if c == '/' && i+1 < len(data) {
			switch data[i+1] {
			case '/':
				end := bytes.IndexAny(data[i+2:], "\r\n")
				if end < 0 {
					return trimTSConfigCommas(out)
				}
				i += end + 1
				out = append(out, ' ')
				continue
			case '*':
				end := bytes.Index(data[i+2:], []byte("*/"))
				if end < 0 {
					return nil
				}
				i += end + 3
				out = append(out, ' ')
				continue
			}
		}
		inString = c == '"'
		out = append(out, c)
	}
	return trimTSConfigCommas(out)
}

func trimTSConfigCommas(data []byte) []byte {
	inString, escaped := false, false
	var previous byte
	for i, c := range data {
		if inString {
			inString = c != '"' || escaped
			escaped = c == '\\' && !escaped
			previous = c
			continue
		}
		inString = c == '"'
		if c == ',' && previous != 0 && previous != '{' && previous != '[' && previous != ',' {
			next := bytes.TrimLeft(data[i+1:], " \t\r\n")
			if len(next) > 0 && (next[0] == '}' || next[0] == ']') {
				data[i] = ' '
			}
		}
		if c != ' ' && c != '\t' && c != '\n' && c != '\r' {
			previous = c
		}
	}
	return data
}

func (r *lexResolver) tsAliasModule(from, specifier string) string {
	if specifier == "" || strings.HasPrefix(specifier, "#") || path.IsAbs(specifier) || strings.ContainsAny(specifier, `\:`) {
		return ""
	}
	options := r.aliases.configByDir[path.Dir(from)]
	if options == nil {
		return ""
	}
	targets, wildcard := options.match(specifier)
	base := options.baseURL
	if base == "" {
		base = options.pathsDir
	}
	for _, target := range targets {
		candidate, ok := tsConfigPath(base, strings.Replace(target, "*", wildcard, 1))
		if !ok {
			return ""
		}
		if file, found := r.tsAliasFile(candidate); found {
			return file
		}
	}
	return ""
}

func (o *tsPathOptions) match(specifier string) ([]string, string) {
	if targets, ok := o.paths[specifier]; ok {
		return targets, ""
	}
	var targets []string
	var wildcard string
	length, ambiguous := -1, false
	for pattern, values := range o.paths {
		prefix, suffix, ok := strings.Cut(pattern, "*")
		if !ok || len(prefix) < length || len(specifier) < len(prefix)+len(suffix) ||
			!strings.HasPrefix(specifier, prefix) || !strings.HasSuffix(specifier, suffix) {
			continue
		}
		if len(prefix) == length {
			ambiguous = true
			continue
		}
		length, ambiguous = len(prefix), false
		targets, wildcard = values, specifier[length:len(specifier)-len(suffix)]
	}
	if ambiguous {
		return nil, ""
	}
	return targets, wildcard
}

// tsSubstitutions orders sources and declaration shadows for explicit
// extensions. Keep the ESM and CommonJS families separate.
func tsSubstitutions(target string) []string {
	ext := path.Ext(target)
	base := strings.TrimSuffix(target, ext)
	switch ext {
	case ".ts", ".js":
		return tsAliasExtensions(base)
	case ".tsx", ".jsx":
		return []string{base + ".tsx", base + ".ts", base + ".d.ts", base + ".jsx", base + ".js"}
	case ".mjs", ".mts":
		return []string{base + ".mts", base + ".d.mts", base + ".mjs"}
	case ".cjs", ".cts":
		return []string{base + ".cts", base + ".d.cts", base + ".cjs"}
	}
	return nil
}

// tsAliasFile returns found for a known shadow as well as a usable module.
// A shadow must stop fallback to a misleading lower-priority target.
func (r *lexResolver) tsAliasFile(target string) (file string, found bool) {
	if isTSDeclaration(target) {
		return "", true
	}
	candidates := tsSubstitutions(target)
	if candidates == nil {
		if _, present := r.aliases.inventory.files[target]; present {
			return "", true
		}
		candidates = tsAliasExtensions(target)
	}
	if file, found := r.selectTSAliasFile(candidates); found {
		return file, true
	}
	manifest := path.Join(target, "package.json")
	if _, present := r.aliases.inventory.files[manifest]; present || r.aliases.inventory.excluded(manifest) {
		return "", true // the package may redirect its entry point
	}
	return r.selectTSAliasFile(tsAliasExtensions(path.Join(target, "index")))
}

func tsAliasExtensions(base string) []string {
	return []string{base + ".ts", base + ".tsx", base + ".d.ts", base + ".js", base + ".jsx"}
}

func (r *lexResolver) selectTSAliasFile(candidates []string) (string, bool) {
	for _, candidate := range candidates {
		if r.aliases.inventory.excluded(candidate) {
			return "", true
		}
		if r.files[candidate] && !isTSDeclaration(candidate) {
			return candidate, true
		}
		if _, present := r.aliases.inventory.files[candidate]; present {
			return "", true
		}
	}
	return "", false
}

func isTSDeclaration(name string) bool {
	return strings.HasSuffix(name, ".d.ts") || strings.HasSuffix(name, ".d.mts") || strings.HasSuffix(name, ".d.cts")
}
