//go:build unix

package cli

import (
	"os"
	"path/filepath"
	"testing"
)

func TestDiscoverRepoRootRefusesStickyWorldWritableAndCrossUID(t *testing.T) {
	// 1. Sticky world-writable directories (like /tmp) must never be accepted as
	// a Git root even if they contain a well-formed .git/HEAD directory.
	base, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	stickyDir := filepath.Join(base, "sticky-tmp")
	if err := os.Mkdir(stickyDir, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Mkdir(filepath.Join(stickyDir, ".git"), 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(stickyDir, ".git", "HEAD"), []byte("ref: refs/heads/main\n"), 0644); err != nil {
		t.Fatal(err)
	}
	sub := filepath.Join(stickyDir, "work")
	if err := os.Mkdir(sub, 0755); err != nil {
		t.Fatal(err)
	}
	if err := os.Chmod(stickyDir, os.ModeSticky|0o777); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(stickyDir, 0755) })
	info, err := os.Stat(stickyDir)
	if err != nil {
		t.Fatal(err)
	}
	if info.Mode()&os.ModeSticky == 0 || info.Mode().Perm()&0o002 == 0 {
		t.Skipf("filesystem did not preserve sticky world-writable bits: %v", info.Mode())
	}
	if got := discoverRepoRoot(sub); got != sub {
		t.Fatalf("sticky world-writable dir accepted as repo root: got %q, want %q", got, sub)
	}

	// 2. Cross-UID directories or .git markers must be refused on Unix.
	ownedDir, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	gitDir := filepath.Join(ownedDir, ".git")
	if err := os.Mkdir(gitDir, 0755); err != nil {
		t.Fatal(err)
	}
	dirInfo, err := os.Stat(ownedDir)
	if err != nil {
		t.Fatal(err)
	}
	gitInfo, err := os.Lstat(gitDir)
	if err != nil {
		t.Fatal(err)
	}
	euid := uint32(os.Geteuid())
	if !isTrustedGitRootForUID(dirInfo, gitInfo, euid) {
		t.Fatalf("expected current UID %d to trust own repo root", euid)
	}
	if isTrustedGitRootForUID(dirInfo, gitInfo, euid+1) {
		t.Fatalf("cross-UID repo root should have been refused")
	}
}
