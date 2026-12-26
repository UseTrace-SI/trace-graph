package graph

import (
	"path/filepath"
	"strings"
)

func goBuildFilename(name string) bool {
	return strings.EqualFold(filepath.Ext(name), ".go") && !strings.HasPrefix(name, "_") && !strings.HasPrefix(name, ".")
}

// goTypeSourceBudget bounds the Go source retained for package-wide type
// checking during one index. A larger checkout keeps syntax evidence for
// every Go call rather than risking the index deadline or memory. Tests
// lower it; production never changes it.
var goTypeSourceBudget = 32 << 20

// goSource is one analyzed Go file, kept for package-wide type checking.
type goSource struct {
	rel string
	src []byte
}

type goTypeOptions struct {
	// Revision analysis supplies its Git tree's inventory instead of listing
	// the checkout. It only needs call targets for review.
	unseenFiles func(dir string, seen map[string]bool) bool
	// modules and workspace describe the source tree being analyzed.
	workspace   bool
	modules     map[string]string
	reviewCalls bool
}

// goTypeStats describes the last package-wide Go type pass. It is stored
// with the generation and reported by health.
type goTypeStats struct {
	Status       string `json:"status"`
	Reason       string `json:"reason,omitempty"`
	Packages     int    `json:"packages"`
	Files        int    `json:"files"`
	SkippedFiles int    `json:"skipped_files"`
	// IncompletePackages have Go files the pass did not see; promoted
	// methods and implements edges of their types keep syntax evidence.
	IncompletePackages int  `json:"incomplete_packages"`
	TypeErrors         int  `json:"type_errors"`
	TypedCalls         int  `json:"typed_calls"`
	DynamicCalls       int  `json:"dynamic_calls"`
	Implements         int  `json:"implements"`
	Dispatch           int  `json:"dispatch"`
	DispatchSkipped    int  `json:"dispatch_skipped"`
	Workspace          bool `json:"workspace,omitempty"`
	// Modules maps each directory with a go.mod to its module path. An empty
	// path means that imports of the module's packages do not resolve.
	Modules map[string]string `json:"modules,omitempty"`
}
