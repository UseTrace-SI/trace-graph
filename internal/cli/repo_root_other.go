//go:build !unix && !windows

package cli

import (
	"fmt"
	"io/fs"
	"os"
)

const excludeNoFollowFlags = 0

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

func isTrustedGitRoot(dir, gitPath string) bool {
	dirInfo, err := os.Stat(dir)
	if err != nil || !dirInfo.IsDir() {
		return false
	}
	_, err = os.Lstat(gitPath)
	return err == nil
}

func lockFileExclusive(*os.File) func() { return func() {} }
