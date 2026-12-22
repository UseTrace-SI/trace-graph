//go:build treesitter

package graph

// The tree-sitter build records no test registrations and no handed-on
// functions, so its answers rest on names and imports alone.

func jsTestsIn(string, string) []jsTest { return nil }

func storedFunctionLines(string, []byte) []LineRange { return nil }
