package cli

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/UseTrace-SI/trace-graph/internal/graph"
)

// dbEnv overrides the default index location when --db is not given.
const dbEnv = "TRACE_GRAPH_DB"

// discoverRepoRoot returns the working-tree root containing dir: the nearest
// ancestor with a valid, trusted .git entry (a directory containing a regular
// HEAD file, or a regular file starting with "gitdir: " in linked worktrees
// and submodules), like Git itself. On Unix, world-writable sticky directories
// (such as /tmp) and directories or .git markers owned by a different user ID
// are refused. Outside a Git checkout dir is the root. Running from a
// subdirectory therefore uses the same index as the root.
func discoverRepoRoot(dir string) string {
	for current := dir; ; {
		if isGitWorktreeRoot(current) {
			return current
		}
		parent := filepath.Dir(current)
		if parent == current {
			return dir
		}
		current = parent
	}
}

// isGitWorktreeRoot reports whether dir is a trusted Git worktree root.
func isGitWorktreeRoot(dir string) bool {
	gitPath := filepath.Join(dir, ".git")
	if !isTrustedGitRoot(dir, gitPath) {
		return false
	}
	info, err := os.Lstat(gitPath)
	if err != nil {
		return false
	}
	if info.IsDir() {
		headInfo, err := os.Lstat(filepath.Join(gitPath, "HEAD"))
		return err == nil && headInfo.Mode().IsRegular()
	}
	if !info.Mode().IsRegular() {
		return false
	}
	f, err := os.OpenFile(gitPath, os.O_RDONLY|excludeNoFollowFlags, 0)
	if err != nil {
		return false
	}
	defer f.Close()
	actual, err := verifyOpenRegularFile(f)
	if err != nil || !os.SameFile(info, actual) {
		return false
	}
	data, err := io.ReadAll(io.LimitReader(f, 4096))
	if err != nil {
		return false
	}
	firstLine, _, _ := strings.Cut(string(data), "\n")
	rawGitDir, ok := strings.CutPrefix(strings.TrimRight(firstLine, "\r"), "gitdir: ")
	if !ok {
		return false
	}
	target := strings.TrimSpace(rawGitDir)
	return target != "" && !strings.ContainsRune(target, 0)
}

// defaultDBPath is <repo>/.trace-graph/graph.db, or <repo>/.trace/graph/graph.db
// in a Trace project without a standalone index.
func defaultDBPath(repo string) string {
	path := filepath.Join(repo, ".trace-graph", "graph.db")
	if _, err := os.Stat(path); os.IsNotExist(err) {
		if _, err := os.Stat(filepath.Join(repo, ".trace", "trace.db")); err == nil {
			return filepath.Join(repo, ".trace", "graph", "graph.db")
		}
	}
	return path
}

var excludeGitMu sync.Mutex

// excludeIndexFromGit keeps an index created inside a Git working tree out
// of "git status" by adding it to the repository's info/exclude file, which
// is local to the clone and never committed. It does nothing when the index
// lies outside the working tree or Git already ignores it, refuses symlinks
// and untrusted gitdir pointers, and is best effort: a missing git binary or
// an unwritable exclude file only leaves the index visible as untracked.
func excludeIndexFromGit(ctx context.Context, repo, db string) error {
	worktree := discoverRepoRoot(repo)
	if abs, err := filepath.Abs(worktree); err == nil {
		worktree = abs
	}
	if resolved, err := filepath.EvalSymlinks(worktree); err == nil {
		worktree = resolved
	}
	wtRoot, err := os.OpenRoot(worktree)
	if err != nil {
		return err
	}
	defer wtRoot.Close()
	dotGit, err := wtRoot.Lstat(".git")
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	if dotGit.Mode()&os.ModeSymlink != 0 {
		return fmt.Errorf("refusing symlinked .git entry")
	}
	if !dotGit.IsDir() && !dotGit.Mode().IsRegular() {
		return fmt.Errorf("refusing non-standard .git entry")
	}
	absDB, err := filepath.Abs(db)
	if err != nil {
		return err
	}
	if resolvedDir, err := filepath.EvalSymlinks(filepath.Dir(absDB)); err == nil {
		absDB = filepath.Join(resolvedDir, filepath.Base(absDB))
	}
	rel, err := filepath.Rel(worktree, absDB)
	if err != nil || rel == "." || rel == ".." || strings.HasPrefix(rel, ".."+string(filepath.Separator)) || filepath.IsAbs(rel) {
		return nil
	}
	rel = filepath.ToSlash(rel)
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	// check-ignore exits 0 when the path is already ignored (for example by
	// .gitignore or Trace's own ".trace/" exclusion), 1 when it is not.
	check := graph.LocalGitCommand(ctx, worktree, "check-ignore", "-q", "--no-index", "--", rel)
	if err := check.Run(); err == nil {
		return nil
	} else if exit := (*exec.ExitError)(nil); !errors.As(err, &exit) || exit.ExitCode() != 1 {
		return err
	}
	gitRoot, err := openValidatedGitCommonRoot(ctx, worktree, wtRoot, dotGit)
	if err != nil {
		return err
	}
	defer gitRoot.Close()
	infoStat, err := gitRoot.Lstat("info")
	if errors.Is(err, fs.ErrNotExist) {
		if mkErr := gitRoot.Mkdir("info", 0755); mkErr != nil && !errors.Is(mkErr, fs.ErrExist) {
			return mkErr
		}
		infoStat, err = gitRoot.Lstat("info")
	}
	if err != nil {
		return err
	}
	if !infoStat.IsDir() {
		return fmt.Errorf("refusing non-directory or symlinked .git/info")
	}
	infoRoot, err := gitRoot.OpenRoot("info")
	if err != nil {
		return err
	}
	defer infoRoot.Close()
	if dot, err := infoRoot.Lstat("."); err != nil || !os.SameFile(infoStat, dot) {
		return fmt.Errorf(".git/info changed while opening")
	}
	// A dedicated index directory is excluded whole; an index file placed
	// elsewhere in the tree is excluded with its SQLite sidecar files.
	var patterns []string
	dir := pathDir(rel)
	if strings.HasSuffix("/"+dir, "/.trace-graph") || strings.HasSuffix("/"+dir, "/.trace/graph") {
		patterns = []string{"/" + escapeGitPattern(dir) + "/"}
	} else {
		patterns = []string{"/" + escapeGitPattern(rel), "/" + escapeGitPattern(rel) + "-*"}
	}
	excludeGitMu.Lock()
	defer excludeGitMu.Unlock()
	f, err := openExcludeFile(infoRoot)
	if err != nil {
		return err
	}
	defer f.Close()
	unlock := lockFileExclusive(f)
	defer unlock()
	const maxExcludeBytes = 1 << 20
	if _, err := f.Seek(0, io.SeekStart); err != nil {
		return err
	}
	existing, err := io.ReadAll(io.LimitReader(f, maxExcludeBytes+1))
	if err != nil {
		return err
	}
	if len(existing) > maxExcludeBytes {
		return fmt.Errorf(".git/info/exclude exceeds 1 MiB")
	}
	lines := map[string]bool{}
	for _, line := range strings.Split(string(existing), "\n") {
		lines[strings.TrimSpace(line)] = true
	}
	var add strings.Builder
	if len(existing) > 0 && !bytes.HasSuffix(existing, []byte("\n")) {
		add.WriteString("\n")
	}
	added := false
	for _, pattern := range patterns {
		if !lines[pattern] {
			add.WriteString(pattern + "\n")
			added = true
		}
	}
	if !added {
		return nil
	}
	if _, err := f.Seek(0, io.SeekEnd); err != nil {
		return err
	}
	if _, err := f.WriteString(add.String()); err != nil {
		return err
	}
	return nil
}

// openExcludeFile opens (or exclusively creates) "exclude" inside infoRoot
// without following symlinks or reparse points, retrying cleanly on benign
// concurrent creation/removal races and verifying via a post-open Lstat that
// no intra-root symlink was followed.
func openExcludeFile(infoRoot *os.Root) (*os.File, error) {
	const maxAttempts = 4
	for attempt := 0; attempt < maxAttempts; attempt++ {
		exStat, statErr := infoRoot.Lstat("exclude")
		if statErr != nil && !errors.Is(statErr, fs.ErrNotExist) {
			return nil, statErr
		}
		if statErr == nil && !exStat.Mode().IsRegular() {
			return nil, fmt.Errorf("refusing non-regular or symlinked .git/info/exclude")
		}
		var (
			f   *os.File
			err error
		)
		if errors.Is(statErr, fs.ErrNotExist) {
			f, err = infoRoot.OpenFile("exclude", os.O_RDWR|os.O_CREATE|os.O_EXCL|excludeNoFollowFlags, 0644)
			if errors.Is(err, fs.ErrExist) {
				continue
			}
		} else {
			f, err = infoRoot.OpenFile("exclude", os.O_RDWR|excludeNoFollowFlags, 0)
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
		}
		if err != nil {
			return nil, err
		}
		actual, err := verifyOpenRegularFile(f)
		if err != nil {
			_ = f.Close()
			return nil, fmt.Errorf("refusing non-regular .git/info/exclude: %w", err)
		}
		if statErr == nil && !os.SameFile(exStat, actual) {
			_ = f.Close()
			return nil, fmt.Errorf(".git/info/exclude changed while opening")
		}
		postStat, err := infoRoot.Lstat("exclude")
		if err != nil {
			_ = f.Close()
			return nil, fmt.Errorf(".git/info/exclude changed while opening: %w", err)
		}
		if !postStat.Mode().IsRegular() || !os.SameFile(postStat, actual) {
			_ = f.Close()
			return nil, fmt.Errorf("refusing symlinked or replaced .git/info/exclude")
		}
		return f, nil
	}
	return nil, fmt.Errorf(".git/info/exclude changed concurrently too many times")
}

// readRegularRootFile reads a small regular file anchored inside root without
// following symlinks.
func readRegularRootFile(root *os.Root, name string, limit int64) ([]byte, error) {
	st, err := root.Lstat(name)
	if err != nil {
		return nil, err
	}
	if !st.Mode().IsRegular() {
		return nil, fmt.Errorf("refusing non-regular or symlinked %s", name)
	}
	f, err := root.OpenFile(name, os.O_RDONLY|excludeNoFollowFlags, 0)
	if err != nil {
		return nil, err
	}
	defer f.Close()
	actual, err := verifyOpenRegularFile(f)
	if err != nil || !os.SameFile(st, actual) {
		return nil, fmt.Errorf("%s changed while opening", name)
	}
	data, err := io.ReadAll(io.LimitReader(f, limit+1))
	if err != nil {
		return nil, err
	}
	if int64(len(data)) > limit {
		return nil, fmt.Errorf("%s exceeds %d bytes", name, limit)
	}
	return data, nil
}

// verifyGitCommonDir checks that root looks like a genuine Git common
// directory (regular HEAD file and real objects directory, neither symlinked).
func verifyGitCommonDir(root *os.Root) error {
	head, err := root.Lstat("HEAD")
	if err != nil || !head.Mode().IsRegular() {
		return fmt.Errorf("git directory lacks a regular HEAD file")
	}
	objects, err := root.Lstat("objects")
	if err != nil || !objects.IsDir() {
		return fmt.Errorf("git directory lacks an objects directory")
	}
	return nil
}

// openValidatedGitCommonRoot opens the repository's common Git directory
// confined via os.OpenRoot, rejecting symlinked .git entries and untrusted
// gitdir pointers that do not point back to worktree.
func openValidatedGitCommonRoot(ctx context.Context, worktree string, wtRoot *os.Root, dotGit fs.FileInfo) (*os.Root, error) {
	if dotGit.IsDir() {
		gitRoot, err := wtRoot.OpenRoot(".git")
		if err != nil {
			return nil, err
		}
		if dot, err := gitRoot.Lstat("."); err != nil || !os.SameFile(dotGit, dot) {
			gitRoot.Close()
			return nil, fmt.Errorf(".git changed while opening")
		}
		if err := verifyGitCommonDir(gitRoot); err != nil {
			gitRoot.Close()
			return nil, err
		}
		return gitRoot, nil
	}

	// Linked worktree, submodule, or --separate-git-dir: .git is a regular file
	// containing "gitdir: <path>".
	data, err := readRegularRootFile(wtRoot, ".git", 4096)
	if err != nil {
		return nil, err
	}
	firstLine, _, _ := strings.Cut(string(data), "\n")
	rawGitDir, ok := strings.CutPrefix(strings.TrimRight(firstLine, "\r"), "gitdir:")
	if !ok {
		return nil, fmt.Errorf("invalid .git file")
	}
	rawGitDir = strings.TrimSpace(rawGitDir)
	if rawGitDir == "" || strings.ContainsRune(rawGitDir, 0) {
		return nil, fmt.Errorf("invalid gitdir pointer")
	}
	gitdirPath := filepath.FromSlash(rawGitDir)
	if !filepath.IsAbs(gitdirPath) {
		gitdirPath = filepath.Join(worktree, gitdirPath)
	}
	gitdirPath = filepath.Clean(gitdirPath)
	gdStat, err := os.Lstat(gitdirPath)
	if err != nil {
		return nil, err
	}
	if !gdStat.IsDir() {
		return nil, fmt.Errorf("refusing symlinked or non-directory gitdir")
	}
	gdRoot, err := os.OpenRoot(gitdirPath)
	if err != nil {
		return nil, err
	}
	if dot, err := gdRoot.Lstat("."); err != nil || !os.SameFile(gdStat, dot) {
		gdRoot.Close()
		return nil, fmt.Errorf("gitdir changed while opening")
	}
	if head, err := gdRoot.Lstat("HEAD"); err != nil || !head.Mode().IsRegular() {
		gdRoot.Close()
		return nil, fmt.Errorf("gitdir lacks a regular HEAD file")
	}

	// Confirm Git itself agrees on the common directory for worktree.
	var commonOut bytes.Buffer
	revCommon := graph.LocalGitCommand(ctx, worktree, "rev-parse", "--git-common-dir")
	revCommon.Stdout = &commonOut
	if err := revCommon.Run(); err != nil {
		gdRoot.Close()
		return nil, err
	}
	revCommonPath := strings.TrimSpace(commonOut.String())
	if revCommonPath == "" {
		gdRoot.Close()
		return nil, fmt.Errorf("empty git common dir")
	}
	if !filepath.IsAbs(revCommonPath) {
		revCommonPath = filepath.Join(worktree, filepath.FromSlash(revCommonPath))
	}
	revCommonStat, err := os.Stat(revCommonPath)
	if err != nil {
		gdRoot.Close()
		return nil, err
	}

	if _, err := gdRoot.Lstat("commondir"); err == nil {
		// Linked worktree: verify the back-pointer (<gitdir>/gitdir -> <worktree>/.git)
		// and validate the resolved common directory.
		backData, err := readRegularRootFile(gdRoot, "gitdir", 4096)
		if err != nil {
			gdRoot.Close()
			return nil, fmt.Errorf("untrusted worktree gitdir: %w", err)
		}
		backPath := strings.TrimSpace(string(backData))
		if backPath == "" {
			gdRoot.Close()
			return nil, fmt.Errorf("empty worktree back-pointer")
		}
		if !filepath.IsAbs(backPath) {
			backPath = filepath.Join(gitdirPath, filepath.FromSlash(backPath))
		}
		backStat, err := os.Lstat(backPath)
		if err != nil || !os.SameFile(dotGit, backStat) {
			gdRoot.Close()
			return nil, fmt.Errorf("worktree gitdir does not point back to this checkout")
		}
		commonData, err := readRegularRootFile(gdRoot, "commondir", 4096)
		gdRoot.Close()
		if err != nil {
			return nil, err
		}
		commonRel := strings.TrimSpace(string(commonData))
		if commonRel == "" || strings.ContainsRune(commonRel, 0) {
			return nil, fmt.Errorf("invalid commondir")
		}
		commonPath := filepath.FromSlash(commonRel)
		if !filepath.IsAbs(commonPath) {
			commonPath = filepath.Join(gitdirPath, commonPath)
		}
		commonPath = filepath.Clean(commonPath)
		commonStat, err := os.Lstat(commonPath)
		if err != nil || !commonStat.IsDir() {
			return nil, fmt.Errorf("refusing symlinked or non-directory commondir")
		}
		if !os.SameFile(commonStat, revCommonStat) {
			return nil, fmt.Errorf("commondir mismatch")
		}
		commonRoot, err := os.OpenRoot(commonPath)
		if err != nil {
			return nil, err
		}
		if dot, err := commonRoot.Lstat("."); err != nil || !os.SameFile(commonStat, dot) {
			commonRoot.Close()
			return nil, fmt.Errorf("commondir changed while opening")
		}
		if err := verifyGitCommonDir(commonRoot); err != nil {
			commonRoot.Close()
			return nil, err
		}
		return commonRoot, nil
	} else if !errors.Is(err, fs.ErrNotExist) {
		gdRoot.Close()
		return nil, err
	}

	// Submodule or --separate-git-dir: verify objects, core.worktree back-pointer,
	// and agreement with rev-parse --git-common-dir.
	if err := verifyGitCommonDir(gdRoot); err != nil {
		gdRoot.Close()
		return nil, err
	}
	if !os.SameFile(gdStat, revCommonStat) {
		gdRoot.Close()
		return nil, fmt.Errorf("gitdir common-dir mismatch")
	}
	cfgStat, err := gdRoot.Lstat("config")
	if err != nil || !cfgStat.Mode().IsRegular() {
		gdRoot.Close()
		return nil, fmt.Errorf("gitdir lacks a regular config file")
	}
	var wtOut bytes.Buffer
	cfgCmd := graph.LocalGitCommand(ctx, gitdirPath, "config", "--file", filepath.Join(gitdirPath, "config"), "--get", "core.worktree")
	cfgCmd.Stdout = &wtOut
	if err := cfgCmd.Run(); err != nil {
		gdRoot.Close()
		return nil, fmt.Errorf("untrusted gitdir without core.worktree back-pointer")
	}
	cfgWT := strings.TrimSpace(wtOut.String())
	if cfgWT == "" {
		gdRoot.Close()
		return nil, fmt.Errorf("empty core.worktree in gitdir")
	}
	if !filepath.IsAbs(cfgWT) {
		cfgWT = filepath.Join(gitdirPath, filepath.FromSlash(cfgWT))
	}
	wtStat, err := wtRoot.Lstat(".")
	if err != nil {
		gdRoot.Close()
		return nil, err
	}
	cfgWTStat, err := os.Stat(cfgWT)
	if err != nil || !os.SameFile(wtStat, cfgWTStat) {
		gdRoot.Close()
		return nil, fmt.Errorf("gitdir core.worktree does not point back to this checkout")
	}
	return gdRoot, nil
}

func pathDir(slashed string) string {
	if i := strings.LastIndex(slashed, "/"); i >= 0 {
		return slashed[:i]
	}
	return ""
}

// escapeGitPattern makes a path match literally in a gitignore pattern.
func escapeGitPattern(path string) string {
	var b strings.Builder
	for i, r := range path {
		switch {
		case strings.ContainsRune(`\*?[`, r):
			b.WriteByte('\\')
		case i == 0 && (r == '#' || r == '!'):
			b.WriteByte('\\')
		}
		b.WriteRune(r)
	}
	escaped := b.String()
	if strings.HasSuffix(escaped, " ") {
		escaped = strings.TrimSuffix(escaped, " ") + `\ `
	}
	return escaped
}
