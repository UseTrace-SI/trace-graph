package graph

import (
	"path"
	"strings"
)

// IsJSTestFile recognizes the JavaScript and TypeScript test suffixes used
// for review evidence. It does not read a runner's configuration.
func IsJSTestFile(file string) bool {
	ext := path.Ext(file)
	switch ext {
	case ".js", ".jsx", ".mjs", ".cjs", ".ts", ".tsx", ".mts", ".cts":
		name := strings.TrimSuffix(path.Base(file), ext)
		return strings.HasSuffix(name, ".test") || strings.HasSuffix(name, ".spec")
	}
	return false
}
