//go:build windows

package graph

import "os"

// openReadOnlyFlags opens regular files read-only on Windows, where POSIX
// O_NONBLOCK does not apply.
const openReadOnlyFlags = os.O_RDONLY
