package cli

import (
	"bytes"
	"context"
	"errors"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/UseTrace-SI/trace-graph/internal/graph"
)

// dbEnv overrides the default index location when --db is not given.
const dbEnv = "TRACE_GRAPH_DB"

// discoverRepoRoot returns the working-tree root containing dir: the nearest
// ancestor with a .git entry (a directory, or a file in linked worktrees and
// submodules), like Git itself. Outside a Git checkout dir is the root.
// Running from a subdirectory therefore uses the same index as the root.
func discoverRepoRoot(dir string) string {
	for current := dir; ; {
		if _, err := os.Lstat(filepath.Join(current, ".git")); err == nil {
			return current
		}
		parent := filepath.Dir(current)
		if parent == current {
			return dir
		}
		current = parent
	}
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

// excludeIndexFromGit keeps an index created inside a Git working tree out
// of "git status" by adding it to the repository's info/exclude file, which
// is local to the clone and never committed. It does nothing when the index
// lies outside the working tree or Git already ignores it, and it is best
// effort: a missing git binary or an unwritable exclude file only leaves the
// index visible as untracked.
func excludeIndexFromGit(ctx context.Context, repo, db string) error {
	worktree := discoverRepoRoot(repo)
	if _, err := os.Lstat(filepath.Join(worktree, ".git")); err != nil {
		return nil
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
	var out bytes.Buffer
	locate := graph.LocalGitCommand(ctx, worktree, "rev-parse", "--git-path", "info/exclude")
	locate.Stdout = &out
	if err := locate.Run(); err != nil {
		return err
	}
	exclude := strings.TrimSpace(out.String())
	if exclude == "" {
		return nil
	}
	if !filepath.IsAbs(exclude) {
		exclude = filepath.Join(worktree, exclude)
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
	existing, err := os.ReadFile(exclude)
	if err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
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
	if err := os.MkdirAll(filepath.Dir(exclude), 0755); err != nil {
		return err
	}
	f, err := os.OpenFile(exclude, os.O_WRONLY|os.O_APPEND|os.O_CREATE, 0644)
	if err != nil {
		return err
	}
	if _, err := f.WriteString(add.String()); err != nil {
		f.Close()
		return err
	}
	return f.Close()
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
