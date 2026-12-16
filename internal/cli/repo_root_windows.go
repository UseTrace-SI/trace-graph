//go:build windows

package cli

import (
	"fmt"
	"io/fs"
	"os"
	"syscall"
	"unsafe"
)

// excludeNoFollowFlags opens any final reparse point (symlink, junction, or
// mount point) itself instead of following it so verifyOpenRegularFile can
// reject it via FILE_ATTRIBUTE_REPARSE_POINT.
const excludeNoFollowFlags = syscall.FILE_FLAG_OPEN_REPARSE_POINT

var (
	kernel32DLL      = syscall.NewLazyDLL("kernel32.dll")
	procLockFileEx   = kernel32DLL.NewProc("LockFileEx")
	procUnlockFileEx = kernel32DLL.NewProc("UnlockFileEx")
)

const (
	lockfileExclusiveLock = 0x00000002
	lockAllBytes          = ^uint32(0)
)

// verifyOpenRegularFile confirms via handle metadata that f is a plain regular
// file and not a Windows reparse point (symlink, junction, or mount point).
func verifyOpenRegularFile(f *os.File) (fs.FileInfo, error) {
	info, err := f.Stat()
	if err != nil {
		return nil, err
	}
	if !info.Mode().IsRegular() {
		return nil, fmt.Errorf("not a regular file")
	}
	data, ok := info.Sys().(*syscall.Win32FileAttributeData)
	if !ok || data.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 {
		return nil, fmt.Errorf("reparse point refused")
	}
	var bhfi syscall.ByHandleFileInformation
	if err := syscall.GetFileInformationByHandle(syscall.Handle(f.Fd()), &bhfi); err != nil {
		return nil, err
	}
	if bhfi.FileAttributes&syscall.FILE_ATTRIBUTE_REPARSE_POINT != 0 || bhfi.FileAttributes&syscall.FILE_ATTRIBUTE_DIRECTORY != 0 {
		return nil, fmt.Errorf("reparse point or directory refused")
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

// lockFileExclusive serializes cross-process updates to .git/info/exclude using
// an exclusive whole-file Windows LockFileEx byte-range lock.
func lockFileExclusive(f *os.File) func() {
	var ov syscall.Overlapped
	r1, _, _ := procLockFileEx.Call(
		f.Fd(),
		uintptr(lockfileExclusiveLock),
		0,
		uintptr(lockAllBytes),
		uintptr(lockAllBytes),
		uintptr(unsafe.Pointer(&ov)),
	)
	if r1 == 0 {
		return func() {}
	}
	return func() {
		var uov syscall.Overlapped
		_, _, _ = procUnlockFileEx.Call(
			f.Fd(),
			0,
			uintptr(lockAllBytes),
			uintptr(lockAllBytes),
			uintptr(unsafe.Pointer(&uov)),
		)
	}
}
