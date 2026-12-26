package graph

import (
	"context"
	"crypto/sha256"
	"database/sql"
	"errors"
	"fmt"
	"io"
	"os"
	pathpkg "path"
	"path/filepath"
	"runtime"
	"sort"
	"strings"
	"time"
)

// Freshness compares the working tree with the last committed index
// generation, using the same source inventory as indexing.
type Freshness struct {
	// State is fresh (the index matches the working tree), stale (sources
	// were changed, added or removed since indexing), missing_index (the
	// repository was never indexed) or unknown (the check did not finish).
	State   string `json:"state"`
	Changed int    `json:"changed_files"`
	Added   int    `json:"added_files"`
	Removed int    `json:"removed_files"`
	// Paths lists up to maxFreshnessPaths of the differing sources.
	Paths     []string `json:"paths,omitempty"`
	Reason    string   `json:"reason,omitempty"`
	IndexedAt int64    `json:"indexed_at,omitempty"`
	CheckedAt int64    `json:"checked_at"`
}

const maxFreshnessPaths = 10

// Freshness states.
const (
	FreshnessFresh   = "fresh"
	FreshnessStale   = "stale"
	FreshnessMissing = "missing_index"
	FreshnessUnknown = "unknown"
)

// Querier is the read access Freshness needs; *sql.DB and *sql.Tx satisfy it.
type Querier interface {
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// CheckFreshness reports whether the index in db still describes the working
// tree of repo. Like a refresh it trusts a source's stored stat key (size,
// times, device and inode); a source whose key differs is hashed, so a
// touched but identical file is not stale. Its cost is one source listing
// plus a stat per source; ctx bounds it, and a check cut short reports
// unknown rather than an error.
func CheckFreshness(ctx context.Context, repo string, db Querier) (Freshness, error) {
	out := Freshness{State: FreshnessUnknown, Paths: []string{}, CheckedAt: time.Now().UnixMilli()}
	root, err := canonicalRoot(repo)
	if err != nil {
		return out, err
	}
	err = db.QueryRowContext(ctx, "SELECT indexed_at FROM repo_state WHERE repo=?", root).Scan(&out.IndexedAt)
	if errors.Is(err, sql.ErrNoRows) || (err != nil && strings.Contains(err.Error(), "no such table")) {
		out.State = FreshnessMissing
		return out, nil
	}
	if err != nil {
		return freshnessInterrupted(ctx, out, err)
	}
	cache, err := readFileCache(ctx, db, root)
	if err != nil {
		return freshnessInterrupted(ctx, out, err)
	}
	anchor, err := os.OpenRoot(root)
	if err != nil {
		return out, err
	}
	defer anchor.Close()
	project, err := checkoutGoProject(anchor)
	if err != nil {
		return out, fmt.Errorf("reading Go configuration: %w", err)
	}
	digestPrefix := fmt.Sprintf("%s@%s/%s:%s:", analyzerVersion, runtime.GOOS, runtime.GOARCH, project.digest)
	start := time.Now()
	seen := map[string]bool{}
	goDirs := map[string]bool{}
	var typeScript tsAliases
	var differing []string
	err = walkSourcesContext(ctx, root, func(rel string, f *os.File) error {
		if err := ctx.Err(); err != nil {
			return err
		}
		rel = filepath.ToSlash(rel)
		seen[rel] = true
		if goTypesEnabled && strings.EqualFold(filepath.Ext(rel), ".go") {
			goDirs[pathpkg.Dir(rel)] = true
		}
		cached, known := cache[rel]
		if !known {
			out.Added++
			differing = append(differing, rel)
			return nil
		}
		if !strings.HasPrefix(cached.digest, digestPrefix) {
			// Indexed by another analyzer version or under another go.mod.
			out.Changed++
			differing = append(differing, rel)
			return nil
		}
		info, err := f.Stat()
		if err != nil {
			return err
		}
		if key := statKey(info, start); key != "" && key == cached.stat {
			return nil
		}
		src, err := io.ReadAll(io.LimitReader(f, maxSourceBytes+1))
		if err != nil {
			return err
		}
		if fmt.Sprintf("%s%x", digestPrefix, sha256.Sum256(src)) != cached.digest {
			out.Changed++
			differing = append(differing, rel)
		}
		return nil
	}, func(inventory tsAliasInventory, read tsConfigReader) error {
		var err error
		typeScript, err = collectTSAliases(ctx, seen, inventory, read)
		return err
	})
	if err != nil {
		return freshnessInterrupted(ctx, out, err)
	}
	for rel := range cache {
		if !seen[rel] {
			out.Removed++
			differing = append(differing, rel)
		}
	}
	dirDigest, _, err := goDirectoryDigest(anchor, project, goDirs)
	if err != nil {
		return freshnessInterrupted(ctx, out, err)
	}
	resolutionStale := false
	var complete int
	var previousGoDirs, previousTS sql.NullString
	resErr := db.QueryRowContext(ctx, "SELECT complete,json_extract(detail,'$.go_dirs_digest'),json_extract(detail,'$.tsconfig_digest') FROM repo_resolution WHERE repo=?", root).Scan(&complete, &previousGoDirs, &previousTS)
	switch {
	case resErr == nil:
		var reasons []string
		if complete != 1 {
			resolutionStale = true
			reasons = append(reasons, "Go type checking was partial")
		}
		if !previousGoDirs.Valid || previousGoDirs.String != dirDigest {
			resolutionStale = true
			reasons = append(reasons, "Go package directories changed since indexing")
		}
		if !previousTS.Valid || previousTS.String != typeScript.digest {
			resolutionStale = true
			reasons = append(reasons, "TypeScript configuration changed since indexing")
		}
		if len(reasons) > 0 {
			out.Reason = strings.Join(reasons, "; ")
		}
	case errors.Is(resErr, sql.ErrNoRows) || strings.Contains(resErr.Error(), "no such table"):
		// Indexes without resolution fingerprints (older builds or SCIP imports)
		// rely on source cache comparisons alone.
	default:
		return freshnessInterrupted(ctx, out, resErr)
	}
	sort.Strings(differing)
	if len(differing) > maxFreshnessPaths {
		differing = differing[:maxFreshnessPaths]
	}
	out.Paths = differing
	out.State = FreshnessFresh
	if out.Changed+out.Added+out.Removed > 0 || resolutionStale {
		out.State = FreshnessStale
	}
	return out, nil
}

// freshnessInterrupted turns a check cut short by its deadline into an
// unknown state; other failures are errors.
func freshnessInterrupted(ctx context.Context, out Freshness, err error) (Freshness, error) {
	if ctx.Err() != nil || errors.Is(err, context.DeadlineExceeded) || errors.Is(err, context.Canceled) {
		out.State, out.Reason = FreshnessUnknown, "the freshness check exceeded its time budget"
		out.Changed, out.Added, out.Removed, out.Paths = 0, 0, 0, []string{}
		return out, nil
	}
	return out, err
}

// CheckIndexedFile fails when source is not the content the index holds for a
// file, whose line numbers then no longer fit.
func CheckIndexedFile(ctx context.Context, db Querier, repo, file string, source []byte) error {
	root, err := canonicalRoot(repo)
	if err != nil {
		return err
	}
	var digest string
	err = db.QueryRowContext(ctx, "SELECT digest FROM file_cache_v2 WHERE repo=? AND path=?", root, file).Scan(&digest)
	switch {
	case errors.Is(err, sql.ErrNoRows):
		return fmt.Errorf("%s is not in the index; run trace-graph refresh", file)
	case err != nil:
		return err
	case !strings.HasSuffix(digest, fmt.Sprintf(":%x", sha256.Sum256(source))):
		return fmt.Errorf("%s changed since it was indexed; run trace-graph refresh", file)
	}
	return nil
}

func readFileCache(ctx context.Context, db Querier, repo string) (map[string]cachedFile, error) {
	rows, err := db.QueryContext(ctx, "SELECT path,digest,COALESCE(stat,'') FROM file_cache_v2 WHERE repo=?", repo)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	cache := map[string]cachedFile{}
	for rows.Next() {
		var path string
		var file cachedFile
		if err := rows.Scan(&path, &file.digest, &file.stat); err != nil {
			return nil, err
		}
		cache[path] = file
	}
	return cache, rows.Err()
}
