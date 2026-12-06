// Package companions mirrors the shape that hid callers: a function called
// only from closures and package-level initializers.
package companions

import (
	_ "unsafe" // for go:linkname
)

// Report is the result of a refresh.
type Report struct{ Errors int }

// Refresh is called only from closures in package cli.
func Refresh(root string) Report { return Report{} }

// Worker runs a callback.
type Worker struct{ run func() }

// Start runs fn on a worker.
func Start(fn func()) *Worker { return &Worker{run: fn} }

var defaultWorker = newWorker()

func newWorker() *Worker { return &Worker{} }

var _ = register("companions")

func register(name string) bool { return name != "" }

func neverCalled() {}

//go:linkname linked example.com/closures/other.linked
func linked() {}
