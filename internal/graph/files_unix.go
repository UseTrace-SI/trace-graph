//go:build !windows

package graph

import (
	"os"
	"syscall"
)

// openReadOnlyFlags opens regular files read-only without blocking on a FIFO
// swapped in between Lstat and OpenFile on Unix systems.
const openReadOnlyFlags = os.O_RDONLY | syscall.O_NONBLOCK
