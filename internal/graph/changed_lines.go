package graph

import (
	"bufio"
	"bytes"
	"context"
	"fmt"
	"regexp"
	"strconv"
	"strings"
)

// LineRange is a run of lines, both ends included.
type LineRange struct {
	Start int `json:"start"`
	End   int `json:"end"`
}

// removedLines are lines the base had between two lines of the head: after
// head line After (0 before the first).
type removedLines struct {
	After int
	Old   LineRange
}

// fileChange is what a diff says about one path of the head revision.
type fileChange struct {
	Path, OldPath string // OldPath is the base's name, "" for an added file
	Deleted       bool
	Added         []LineRange
	Removed       []removedLines
}

const maxPatchBytes = 64 << 20

var hunkHeader = regexp.MustCompile(`^@@ -(\d+)(?:,(\d+))? \+(\d+)(?:,(\d+))? @@`)

// ChangedLines lists the changed lines of the text files that differ between
// the pair's commits. A moved file is compared with its old content.
func (p *RevisionPair) changedLines(ctx context.Context) ([]fileChange, error) {
	patch, err := revisionOutput(ctx, p.root, maxPatchBytes, "-c", "core.quotePath=false", "diff-tree", "-r", "-p", "--no-color", "--no-ext-diff", "--no-textconv",
		"--unified=0", "--inter-hunk-context=0", "--find-renames", "--src-prefix=a/", "--dst-prefix=b/", p.BaseCommit, p.HeadCommit, "--")
	if err != nil {
		return nil, fmt.Errorf("reading the changed lines: %w", err)
	}
	return parsePatch(patch)
}

// parsePatch reads a patch without context lines. Hunk counts say how many
// content lines follow, so content that looks like a header is never one.
func parsePatch(patch []byte) ([]fileChange, error) {
	var out []fileChange
	var current *fileChange
	name := func(field, prefix string) (string, error) {
		field = strings.TrimSuffix(field, "\t") // Git ends a name with spaces with a tab
		if strings.HasPrefix(field, `"`) {
			unquoted, err := strconv.Unquote(field)
			if err != nil {
				return "", fmt.Errorf("unreadable path %s in a patch", field)
			}
			field = unquoted
		}
		if field == "/dev/null" {
			return "", nil
		}
		path, ok := strings.CutPrefix(field, prefix)
		if !ok {
			return "", fmt.Errorf("unexpected path %q in a patch", field)
		}
		return path, nil
	}
	reader := bufio.NewReader(bytes.NewReader(patch))
	next := func() (string, bool) {
		line, err := reader.ReadString('\n')
		if line == "" && err != nil {
			return "", false
		}
		return strings.TrimSuffix(line, "\n"), true
	}
	for {
		line, more := next()
		if !more {
			break
		}
		switch {
		case strings.HasPrefix(line, "diff --git "):
			current = nil
		case strings.HasPrefix(line, "--- "):
			old, err := name(line[4:], "a/")
			if err != nil {
				return nil, err
			}
			out = append(out, fileChange{OldPath: old})
			current = &out[len(out)-1]
		case strings.HasPrefix(line, "+++ ") && current != nil:
			path, err := name(line[4:], "b/")
			if err != nil {
				return nil, err
			}
			current.Path, current.Deleted = path, path == ""
			if current.Deleted {
				current.Path = current.OldPath
			}
		case strings.HasPrefix(line, "@@ "):
			match := hunkHeader.FindStringSubmatch(line)
			if match == nil || current == nil {
				return nil, fmt.Errorf("unreadable hunk in a patch")
			}
			numbers := [4]int{0, 1, 0, 1}
			for i, text := range match[1:] {
				if text == "" {
					continue
				}
				value, err := strconv.Atoi(text)
				if err != nil {
					return nil, fmt.Errorf("unreadable hunk in a patch: %w", err)
				}
				numbers[i] = value
			}
			oldStart, oldCount, start, count := numbers[0], numbers[1], numbers[2], numbers[3]
			if count > 0 {
				current.Added = append(current.Added, LineRange{start, start + count - 1})
			}
			if oldCount > 0 {
				after := start
				if count > 0 {
					after = start - 1
				}
				current.Removed = append(current.Removed, removedLines{After: after, Old: LineRange{oldStart, oldStart + oldCount - 1}})
			}
			for remaining := oldCount + count; remaining > 0; remaining-- {
				if _, more := next(); !more {
					return nil, fmt.Errorf("a patch ends within a hunk")
				}
				// "\ No newline at end of file" follows a line and is not one.
				if peek, err := reader.Peek(2); err == nil && string(peek) == `\ ` {
					next()
				}
			}
		}
	}
	return out, nil
}
