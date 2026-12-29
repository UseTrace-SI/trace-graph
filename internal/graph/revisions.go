package graph

import (
	"bufio"
	"bytes"
	"context"
	"crypto/sha256"
	"database/sql"
	"encoding/hex"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode"
	"unicode/utf8"
)

type revisionEntry struct {
	mode, kind, oid, file string
	size                  int64
}
type revision struct {
	commit   string
	entries  []revisionEntry
	policy   []byte
	excluded func(string) bool
}
type RevisionPair struct {
	BaseCommit         string `json:"base_commit"`
	HeadCommit         string `json:"head_commit"`
	PolicyHash         string `json:"policy_hash"`
	ReviewPolicyCommit string `json:"review_policy_commit,omitempty"`
	root               string
	base, head         revision
	excluded           func(string) bool
}
type RevisionStats struct {
	Files             int          `json:"files"`
	Excluded          int          `json:"excluded"`
	NonRegular        int          `json:"non_regular"`
	Observations      int          `json:"observations"`
	SourceBytes       int64        `json:"source_bytes"`
	GoTypes           *goTypeStats `json:"go_types,omitempty"`
	sources           []revisionSource
	paths             map[string]bool
	shapes            map[string]symbolShape
	typeScriptConfigs map[string]bool
}

// Git flags are probed once so an older Git is not handed an option it cannot
// parse. GIT_NO_LAZY_FETCH and GIT_NO_REPLACE_OBJECTS are set on every call as
// the environment-level fallback; --no-lazy-fetch is only added when supported.
var gitVersionProbe struct {
	sync.Once
	major, minor int
	err          error
}

// gitMeetsVersion reports whether the installed Git is at least the given
// version. Test helpers expose it as a skip guard for version-sensitive cases.
func gitMeetsVersion(major, minor int) bool {
	gitVersionProbe.Do(func() {
		out, err := exec.Command("git", "--version").Output()
		if err != nil {
			gitVersionProbe.err = err
			return
		}
		fields := strings.Fields(string(out))
		if len(fields) < 3 {
			gitVersionProbe.err = fmt.Errorf("could not parse %q", strings.TrimSpace(string(out)))
			return
		}
		parts := strings.Split(fields[2], ".")
		gitVersionProbe.major, err = strconv.Atoi(parts[0])
		if err != nil {
			gitVersionProbe.err = err
			return
		}
		if len(parts) > 1 {
			gitVersionProbe.minor, err = strconv.Atoi(parts[1])
			if err != nil {
				gitVersionProbe.err = err
			}
		}
	})
	if gitVersionProbe.err != nil {
		return false
	}
	if gitVersionProbe.major != major {
		return gitVersionProbe.major > major
	}
	return gitVersionProbe.minor >= minor
}

// revisionCmd keeps Git's diagnostics so a failed command never degrades to an
// opaque "exit status 129" (for example when an option is unsupported).
type revisionCmd struct {
	*exec.Cmd
	stderr bytes.Buffer
}

func (c *revisionCmd) failure(err error) error {
	detail := strings.TrimSpace(c.stderr.String())
	if detail == "" {
		return fmt.Errorf("local Git comparison command failed (locally available Git objects and a supported Git version may be required): %w", err)
	}
	return fmt.Errorf("local Git comparison command failed (locally available Git objects and a supported Git version may be required): %w: %s", err, detail)
}

// localGitCommand is the only way Graph runs Git. Hooks export GIT_DIR,
// GIT_WORK_TREE, GIT_INDEX_FILE and GIT_CONFIG_* to their children, so ambient
// GIT_* variables are dropped rather than allowed to redirect a command to
// another repository, index or configuration. The explicit flags fail closed
// on older Git, prohibit lazy network fetches and replacement objects, avoid
// index refreshes and never run a configured filesystem-monitor command.
func localGitCommand(ctx context.Context, root string, args ...string) *exec.Cmd {
	flags := []string{"--no-pager"}
	if gitMeetsVersion(2, 45) {
		flags = append(flags, "--no-lazy-fetch")
	}
	flags = append(flags, "--no-replace-objects", "--no-optional-locks", "-c", "core.fsmonitor=false", "-C", root)
	cmd := exec.CommandContext(ctx, "git", append(flags, args...)...)
	for _, value := range os.Environ() {
		if !strings.HasPrefix(strings.ToUpper(value), "GIT_") {
			cmd.Env = append(cmd.Env, value)
		}
	}
	cmd.Env = append(cmd.Env, "GIT_TERMINAL_PROMPT=0", "GIT_NO_LAZY_FETCH=1", "GIT_NO_REPLACE_OBJECTS=1", "GIT_OPTIONAL_LOCKS=0")
	cmd.WaitDelay = time.Second
	return cmd
}

// LocalGitCommand gives read-only CLI history scans the same isolation as
// indexing and revision comparison.
func LocalGitCommand(ctx context.Context, root string, args ...string) *exec.Cmd {
	return localGitCommand(ctx, root, args...)
}

// No checkout or filter runs for revision comparisons.
func revisionGit(ctx context.Context, root string, args ...string) *revisionCmd {
	result := &revisionCmd{Cmd: localGitCommand(ctx, root, args...)}
	result.Cmd.Stderr = &result.stderr
	return result
}

type revisionBuffer struct {
	bytes.Buffer
	limit int
}

func (b *revisionBuffer) Write(p []byte) (int, error) {
	if len(p) > b.limit-b.Len() {
		return 0, fmt.Errorf("output from Git exceeds the comparison budget")
	}
	return b.Buffer.Write(p)
}
func revisionOutput(ctx context.Context, root string, limit int, args ...string) ([]byte, error) {
	var out revisionBuffer
	out.limit = limit
	cmd := revisionGit(ctx, root, args...)
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return nil, cmd.failure(err)
	}
	return out.Bytes(), nil
}
func objectID(value string) bool {
	if len(value) != 40 && len(value) != 64 {
		return false
	}
	_, err := hex.DecodeString(value)
	return err == nil && value == strings.ToLower(value)
}
func resolveCommit(ctx context.Context, root, ref string) (string, error) {
	if ref == "" || len(ref) > 256 || strings.HasPrefix(ref, "-") || strings.ContainsFunc(ref, unicode.IsControl) || !utf8.ValidString(ref) {
		return "", fmt.Errorf("revision must be a valid commit reference of at most 256 bytes")
	}
	out, err := revisionOutput(ctx, root, 1024, "rev-parse", "--verify", "--end-of-options", ref+"^{commit}")
	if err != nil {
		return "", err
	}
	oid := strings.TrimSpace(string(out))
	if !objectID(oid) {
		return "", fmt.Errorf("invalid commit identity returned by Git")
	}
	return oid, nil
}
func readProjectPolicy(root string) ([]byte, error) {
	anchor, err := os.OpenRoot(root)
	if err != nil {
		return nil, err
	}
	defer anchor.Close()
	expected, err := anchor.Lstat(".traceignore")
	if os.IsNotExist(err) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	if !expected.Mode().IsRegular() || expected.Size() > 65536 {
		return nil, fmt.Errorf(".traceignore must be a regular file of at most 64 KiB")
	}
	file, err := anchor.OpenFile(".traceignore", openReadOnlyFlags, 0)
	if err != nil {
		return nil, err
	}
	defer file.Close()
	actual, err := file.Stat()
	if err != nil || !os.SameFile(expected, actual) {
		return nil, fmt.Errorf(".traceignore changed while opening")
	}
	data, err := io.ReadAll(io.LimitReader(file, 65537))
	if err != nil {
		return nil, err
	}
	if len(data) > 65536 {
		return nil, fmt.Errorf(".traceignore exceeds 64 KiB")
	}
	return data, nil
}
func listRevision(ctx context.Context, root, commit string) (revision, error) {
	result := revision{commit: commit}
	data, err := revisionOutput(ctx, root, 4<<20, "ls-tree", "--full-tree", "-r", "-z", "--long", commit)
	if err != nil {
		return result, err
	}
	if len(data) > 0 && data[len(data)-1] != 0 {
		return result, fmt.Errorf("incomplete Git tree listing")
	}
	seen := map[string]bool{}
	for _, record := range bytes.Split(data, []byte{0}) {
		if len(record) == 0 {
			continue
		}
		parts := bytes.SplitN(record, []byte{'\t'}, 2)
		if len(parts) != 2 {
			return result, fmt.Errorf("invalid Git tree entry")
		}
		fields := strings.Fields(string(parts[0]))
		file := string(parts[1])
		// A backslash is a legal filename byte on Unix and Git emits it raw
		// under -z, so it must not be rejected here. The remaining checks still
		// block the genuine traversal/control hazards: absolute paths, ".."
		// escapes (via path.Clean and the explicit prefix), NUL and other
		// control bytes, invalid UTF-8, oversized and duplicate paths.
		if len(fields) != 4 || !objectID(fields[2]) || !utf8.ValidString(file) || len(file) > 4096 || file == "." || path.Clean(file) != file || path.IsAbs(file) || strings.HasPrefix(file, "../") || strings.ContainsFunc(file, unicode.IsControl) || seen[file] {
			return result, fmt.Errorf("invalid, duplicate or oversized Git tree path")
		}
		seen[file] = true
		if len(seen) > 100000 {
			return result, fmt.Errorf("revision from Git exceeds 100000 entries")
		}
		size := int64(-1)
		if fields[3] != "-" {
			size, err = strconv.ParseInt(fields[3], 10, 64)
			if err != nil || size < 0 {
				return result, fmt.Errorf("invalid Git blob size")
			}
		}
		result.entries = append(result.entries, revisionEntry{fields[0], fields[1], fields[2], file, size})
	}
	batch, err := startRevisionBatch(ctx, root)
	if err != nil {
		return result, err
	}
	defer batch.stop(false)
	for _, entry := range result.entries {
		if entry.file == ".traceignore" {
			if !entry.regular() {
				return result, fmt.Errorf("committed .traceignore must be a regular file")
			}
			result.policy, err = batch.read(entry, 65536)
			if err != nil {
				return result, err
			}
			break
		}
	}
	if err := batch.stop(true); err != nil {
		return result, err
	}
	result.excluded, err = parseProjectExclusions(result.policy)
	return result, err
}
func (e revisionEntry) regular() bool {
	return e.kind == "blob" && (e.mode == "100644" || e.mode == "100755")
}

// Exclusions are the union of the working policy and both committed policies;
// removing a later ignore rule never exposes a previously excluded source.
func PrepareRevisionPair(ctx context.Context, root, base, head string) (*RevisionPair, error) {
	return PrepareRevisionPairWithPolicy(ctx, root, base, head, "")
}

// PrepareRevisionPairWithPolicy carries the original PR merge base's ignore
// policy into the two analyzed revisions of a follow-up review.
func PrepareRevisionPairWithPolicy(ctx context.Context, root, base, head, policyRef string) (*RevisionPair, error) {
	canonical, err := filepath.Abs(root)
	if err != nil {
		return nil, err
	}
	canonical, err = filepath.EvalSymlinks(canonical)
	if err != nil {
		return nil, err
	}
	top, err := revisionOutput(ctx, canonical, 4096, "rev-parse", "--show-toplevel")
	if err != nil {
		return nil, err
	}
	topPath := strings.TrimSuffix(strings.TrimSuffix(string(top), "\n"), "\r")
	gitRoot, err := filepath.EvalSymlinks(filepath.FromSlash(topPath))
	if err != nil || gitRoot != canonical {
		return nil, fmt.Errorf("--repo must select the Git working-tree root")
	}
	current, err := readProjectPolicy(canonical)
	if err != nil {
		return nil, err
	}
	ignoreCurrent, err := parseProjectExclusions(current)
	if err != nil {
		return nil, err
	}
	baseID, err := resolveCommit(ctx, canonical, base)
	if err != nil {
		return nil, err
	}
	headID, err := resolveCommit(ctx, canonical, head)
	if err != nil {
		return nil, err
	}
	before, err := listRevision(ctx, canonical, baseID)
	if err != nil {
		return nil, err
	}
	after, err := listRevision(ctx, canonical, headID)
	if err != nil {
		return nil, err
	}
	policies := [][]byte{current, before.policy, after.policy}
	var policyCommit string
	var ignoreReviewBase func(string) bool
	if policyRef != "" {
		policyCommit, err = resolveCommit(ctx, canonical, policyRef)
		if err != nil {
			return nil, fmt.Errorf("resolving the review policy commit: %w", err)
		}
		policy, err := listRevision(ctx, canonical, policyCommit)
		if err != nil {
			return nil, fmt.Errorf("reading the review policy commit: %w", err)
		}
		policies = append(policies, policy.policy)
		ignoreReviewBase = policy.excluded
	}
	sum := sha256.New()
	for _, policy := range policies {
		digest := sha256.Sum256(policy)
		sum.Write(digest[:])
	}
	return &RevisionPair{BaseCommit: baseID, HeadCommit: headID, PolicyHash: fmt.Sprintf("%x", sum.Sum(nil)), ReviewPolicyCommit: policyCommit,
		root: canonical, base: before, head: after, excluded: func(file string) bool {
			return excludedSource(file) || ignoreCurrent(file) || before.excluded(file) || after.excluded(file) ||
				(ignoreReviewBase != nil && ignoreReviewBase(file))
		}}, nil
}

type revisionBatch struct {
	cmd    *revisionCmd
	input  io.WriteCloser
	output *bufio.Reader
	closed bool
}

func startRevisionBatch(ctx context.Context, root string) (*revisionBatch, error) {
	cmd := revisionGit(ctx, root, "cat-file", "--batch")
	input, err := cmd.StdinPipe()
	if err != nil {
		return nil, err
	}
	output, err := cmd.StdoutPipe()
	if err != nil {
		input.Close()
		return nil, err
	}
	if err := cmd.Start(); err != nil {
		input.Close()
		output.Close()
		return nil, err
	}
	return &revisionBatch{cmd: cmd, input: input, output: bufio.NewReader(output)}, nil
}
func (b *revisionBatch) read(entry revisionEntry, limit int64) ([]byte, error) {
	if !entry.regular() || entry.size < 0 || entry.size > limit {
		return nil, fmt.Errorf("committed source exceeds its size budget or is not regular")
	}
	if _, err := fmt.Fprintln(b.input, entry.oid); err != nil {
		return nil, err
	}
	header, err := b.output.ReadSlice('\n')
	if err != nil {
		return nil, fmt.Errorf("reading local object header: %w", err)
	}
	fields := strings.Fields(string(header))
	if len(fields) != 3 || fields[0] != entry.oid || fields[1] != "blob" {
		return nil, fmt.Errorf("object from Git is unavailable locally or has an unexpected identity/type")
	}
	size, err := strconv.ParseInt(fields[2], 10, 64)
	if err != nil || size != entry.size || size > limit {
		return nil, fmt.Errorf("object size from Git does not match its tree entry")
	}
	data := make([]byte, int(size))
	if _, err := io.ReadFull(b.output, data); err != nil {
		return nil, err
	}
	end, err := b.output.ReadByte()
	if err == nil && end == '\r' {
		end, err = b.output.ReadByte()
	}
	if err != nil || end != '\n' {
		return nil, fmt.Errorf("incomplete Git object response")
	}
	return data, nil
}
func (b *revisionBatch) stop(success bool) error {
	if b.closed {
		return nil
	}
	b.closed = true
	b.input.Close()
	if !success {
		_ = b.cmd.Process.Kill()
	}
	if err := b.cmd.Wait(); err != nil {
		return b.cmd.failure(err)
	}
	return nil
}

// A revision can only be analyzed into an ephemeral in-memory index. This
// prevents a caller accidentally replacing the project's persistent graph.
func (p *RevisionPair) Analyze(ctx context.Context, side string, db *sql.DB) (RevisionStats, error) {
	return p.analyze(ctx, side, db, analyzeSymbols)
}

// AnalyzeForReview resolves Go call targets from the committed source and
// inventory, leaving the working tree and the cached project graph unused.
func (p *RevisionPair) AnalyzeForReview(ctx context.Context, side string, db *sql.DB) (RevisionStats, error) {
	return p.analyze(ctx, side, db, analyzeCalls)
}

// AnalyzeForTests also records what a call through an interface or a passed
// function may reach, and leaves out sources over 8 MiB, as the project index
// does.
func (p *RevisionPair) AnalyzeForTests(ctx context.Context, side string, db *sql.DB) (RevisionStats, error) {
	return p.analyze(ctx, side, db, analyzeEverything)
}

// revisionDepth is how much a revision analysis records.
type revisionDepth int

const (
	analyzeSymbols revisionDepth = iota
	analyzeCalls
	analyzeEverything
)

// maxRevisionRows bounds the memory of one analyzed revision. A repository
// of 860 files and 7,000 declarations needs about 140,000 rows.
const maxRevisionRows = 500000

func (p *RevisionPair) analyze(ctx context.Context, side string, db *sql.DB, depth revisionDepth) (RevisionStats, error) {
	stats := RevisionStats{}
	reviewCalls := depth != analyzeSymbols
	selected := p.base
	if side == "head" {
		selected = p.head
	} else if side != "base" {
		return stats, fmt.Errorf("comparison side must be base or head")
	}
	stats.paths = make(map[string]bool, len(selected.entries))
	for _, entry := range selected.entries {
		stats.paths[entry.file] = true
		for i := 0; i < len(entry.file); i++ {
			if entry.file[i] == '/' {
				stats.paths[entry.file[:i]] = true
			}
		}
	}
	rows, err := db.QueryContext(ctx, "PRAGMA database_list")
	if err != nil {
		return stats, err
	}
	for rows.Next() {
		var seq int
		var name, file string
		if err := rows.Scan(&seq, &name, &file); err != nil {
			rows.Close()
			return stats, err
		}
		if file != "" {
			rows.Close()
			return stats, fmt.Errorf("revision analysis requires an in-memory index")
		}
	}
	err = rows.Err()
	rows.Close()
	if err != nil {
		return stats, err
	}
	batch, err := startRevisionBatch(ctx, p.root)
	if err != nil {
		return stats, err
	}
	defer batch.stop(false)
	goConfigs := map[string]revisionEntry{}
	for _, entry := range selected.entries {
		if entry.file == "go.work" || path.Base(entry.file) == "go.mod" {
			goConfigs[entry.file] = entry
		}
	}
	project, err := readGoProject(func(name string) ([]byte, bool, error) {
		entry, ok := goConfigs[name]
		if !ok || p.excluded(name) {
			return nil, ok, nil
		}
		if !entry.regular() && name == "go.mod" {
			return nil, true, fmt.Errorf("committed go.mod must be regular")
		}
		if name != "go.mod" && (!entry.regular() || entry.size > maxGoConfigBytes) {
			return nil, true, nil
		}
		data, err := batch.read(entry, maxGoConfigBytes)
		return data, true, err
	})
	if err != nil {
		return stats, err
	}
	module := project.syntaxModule()
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		return stats, err
	}
	defer tx.Rollback()
	for _, table := range []string{"relations", "symbols", "file_cache_v2", "repo_state", "repo_resolution"} {
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE repo=?", p.root); err != nil {
			return stats, err
		}
	}
	writer := &indexWriter{tx: tx, moduleOverride: &module, maxRecords: maxRevisionRows}
	if depth != analyzeEverything {
		writer.shapes = map[string]symbolShape{} // refuses ambiguous identities
	}
	defer writer.close()
	var goFiles revisionGoFiles
	if reviewCalls && goTypesEnabled {
		goFiles = collectRevisionGoFiles(selected.entries)
	}
	inventory := make(map[string]bool, len(selected.entries))
	configs := map[string]revisionEntry{}
	exports := jsExportIndex{}
	for _, entry := range selected.entries {
		if err := ctx.Err(); err != nil {
			return stats, err
		}
		excluded := p.excluded(entry.file)
		inventory[entry.file] = !excluded && entry.regular()
		if strings.HasSuffix(entry.file, ".json") {
			configs[entry.file] = entry
		}
		if excluded {
			stats.Excluded++
			continue
		}
		if !entry.regular() {
			stats.NonRegular++
			continue
		}
		if !supportedFile(strings.ToLower(path.Ext(entry.file))) {
			continue
		}
		if entry.size > maxSourceBytes && depth == analyzeEverything {
			continue // as in the project index; TestsForChange lists it
		}
		if entry.size > 8<<20 || stats.SourceBytes+entry.size > 512<<20 {
			return stats, fmt.Errorf("revision exceeds 8 MiB per source or 512 MiB total")
		}
		data, err := batch.read(entry, 8<<20)
		if err != nil {
			return stats, err
		}
		if goFiles.contains(entry.file) {
			goFiles.retain(entry.file, data)
		}
		batch := writer.batch(entry.file)
		if _, err := analyzeContained(p.root, entry.file, entry.file, data, batch); err != nil {
			return stats, err
		}
		if err := writer.flush(p.root, batch); err != nil {
			return stats, err
		}
		if batch.warning() == "" {
			exports.add(entry.file, batch.jsExports)
		}
		stats.Files++
		stats.SourceBytes += entry.size
		stats.sources = append(stats.sources, revisionSource{file: entry.file, extension: strings.ToLower(path.Ext(entry.file)), hash: fmt.Sprintf("%x", sha256.Sum256(data))})
	}
	if err := resolveCalls(ctx, tx, p.root); err != nil {
		return stats, err
	}
	paths := make([]string, 0, len(stats.sources))
	sourcePaths := make(map[string]bool, len(stats.sources))
	for _, source := range stats.sources {
		paths = append(paths, source.file)
		sourcePaths[source.file] = true
	}
	if reviewCalls {
		stats.typeScriptConfigs = map[string]bool{}
	}
	aliases, err := collectTSAliases(ctx, sourcePaths, tsAliasInventory{files: inventory, excluded: p.excluded}, func(name string) ([]byte, bool, error) {
		entry, exists := configs[name]
		if !exists || !inventory[name] || entry.size > maxTSConfigBytes {
			return nil, exists, nil
		}
		if reviewCalls {
			stats.typeScriptConfigs[name] = true
		}
		data, err := batch.read(entry, maxTSConfigBytes)
		return data, true, err
	})
	if err != nil {
		return stats, fmt.Errorf("reading committed TypeScript path mappings: %w", err)
	}
	if err := resolveLexicalFiles(ctx, tx, p.root, paths, aliases, exports); err != nil {
		return stats, fmt.Errorf("resolving committed imports and lexical calls: %w", err)
	}
	if reviewCalls {
		dirs := map[string]bool{}
		for _, file := range paths {
			if goTypesEnabled && goBuildFilename(path.Base(file)) {
				dirs[path.Dir(file)] = true
			}
		}
		modules, err := project.modules(dirs)
		if err != nil {
			return stats, err
		}
		typeStats, err := resolveGoTypes(ctx, tx, p.root, goFiles.sources, goFiles.overBudget, goTypeOptions{
			unseenFiles: goFiles.unseen, reviewCalls: depth == analyzeCalls,
			modules: modules, workspace: project.workspace != nil,
		})
		if err != nil {
			return stats, fmt.Errorf("resolving committed Go calls: %w", err)
		}
		if depth == analyzeEverything {
			// Test names must use the exact module selection of this commit.
			if err := saveGoStats(ctx, tx, p.root, typeStats); err != nil {
				return stats, err
			}
		}
		// Review statistics never include module names from the source.
		typeStats.Modules = nil
		stats.GoTypes = &typeStats
	}
	if err := batch.stop(true); err != nil {
		return stats, err
	}
	if err := tx.Commit(); err != nil {
		return stats, err
	}
	stats.Observations = writer.records
	stats.shapes = writer.shapes
	return stats, nil
}

// IsolatedTypeScriptConfigChanges identifies changes confined to config
// files the analyzer consulted. Identical remaining tree entries let a caller
// compare the same observed call site without conflating source edits.
func (p *RevisionPair) IsolatedTypeScriptConfigChanges(base, head RevisionStats, limit int) []string {
	if len(base.typeScriptConfigs)+len(head.typeScriptConfigs) == 0 {
		return nil
	}
	previous := make(map[string]revisionEntry, len(p.base.entries))
	for _, entry := range p.base.entries {
		previous[entry.file] = entry
	}
	var changes []string
	add := func(name string) bool {
		if len(changes) == limit || (!base.typeScriptConfigs[name] && !head.typeScriptConfigs[name]) {
			return false
		}
		changes = append(changes, name)
		return true
	}
	for _, entry := range p.head.entries {
		if previous[entry.file] != entry && !add(entry.file) {
			return nil
		}
		delete(previous, entry.file)
	}
	for name := range previous {
		if !add(name) {
			return nil
		}
	}
	sort.Strings(changes)
	return changes
}

// HeadSource reads files of the pair's head that the analysis may use.
func (p *RevisionPair) HeadSource(ctx context.Context) SourceReader { return p.source(ctx, p.head) }

func (p *RevisionPair) source(ctx context.Context, side revision) SourceReader {
	entries := make(map[string]revisionEntry, len(side.entries))
	for _, entry := range side.entries {
		entries[entry.file] = entry
	}
	return func(file string) ([]byte, bool, error) {
		entry, ok := entries[file]
		if !ok || !entry.regular() || entry.size > 8<<20 || p.excluded(file) {
			return nil, false, nil
		}
		batch, err := startRevisionBatch(ctx, p.root)
		if err != nil {
			return nil, false, err
		}
		defer batch.stop(false)
		data, err := batch.read(entry, 8<<20)
		if err != nil {
			return nil, false, err
		}
		return data, true, batch.stop(true)
	}
}

// withoutLines lists the files that differ and have no lines in the patch,
// such as binary files. A file that only moved is not one of them.
func (p *RevisionPair) withoutLines(changes []fileChange) []fileChange {
	listed := map[string]bool{}
	for _, change := range changes {
		listed[change.Path], listed[change.OldPath] = true, true
	}
	base, moved := map[string]revisionEntry{}, map[string]bool{}
	for _, entry := range p.base.entries {
		base[entry.file], moved[entry.oid] = entry, true
	}
	var out []fileChange
	for _, entry := range p.head.entries {
		if !listed[entry.file] && base[entry.file].oid != entry.oid && !moved[entry.oid] && entry.size != 0 {
			out = append(out, fileChange{Path: entry.file, OldPath: base[entry.file].file})
		}
	}
	return out
}
