//go:build unix

package cli

import (
	"errors"
	"fmt"
	"io/fs"
	"os"
	"syscall"
)

// excludeNoFollowFlags refuses symlinks atomically and never blocks on a FIFO
// when opening .git/info/exclude or .git markers.
const excludeNoFollowFlags = syscall.O_NOFOLLOW | syscall.O_NONBLOCK

// verifyOpenRegularFile confirms via fstat that the opened file descriptor is a
// regular file.
func verifyOpenRegularFile(f *os.File) (fs.FileInfo, error) {
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file")
	}
	return info, nil
}

// isTrustedGitRoot reports whether dir and its .git entry satisfy Unix
// ownership and directory safety checks. It refuses world-writable sticky
// directories (such as /tmp) and directories or .git markers owned by a
// different effective user ID.
func isTrustedGitRoot(dir, gitPath string) bool {
	dirInfo, err := os.Stat(dir)
	if err != nil {
		return false
	}
	gitInfo, err := os.Lstat(gitPath)
	if err != nil {
		return false
	}
	return isTrustedGitRootForUID(dirInfo, gitInfo, uint32(os.Geteuid()))
}

func isTrustedGitRootForUID(dirInfo, gitInfo fs.FileInfo, euid uint32) bool {
	if !dirInfo.IsDir() {
		return false
	}
	if dirInfo.Mode()&os.ModeSticky != 0 && dirInfo.Mode().Perm()&0o002 != 0 {
		return false
	}
	if st, ok := dirInfo.Sys().(*syscall.Stat_t); ok && st.Uid != euid {
		return false
	}
	if st, ok := gitInfo.Sys().(*syscall.Stat_t); ok && st.Uid != euid {
		return false
	}
	return true
}

// lockFileExclusive serializes cross-process updates to .git/info/exclude so
// concurrent refreshes never append duplicate patterns.
func lockFileExclusive(f *os.File) func() {
	fd := int(f.Fd())
	for {
		err := syscall.Flock(fd, syscall.LOCK_EX)
		if !errors.Is(err, syscall.EINTR) {
			if err != nil {
				return func() {}
			}
			return func() { _ = syscall.Flock(fd, syscall.LOCK_UN) }
		}
	}
}
