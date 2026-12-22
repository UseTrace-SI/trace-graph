package graph

import (
	"context"
	"reflect"
	"runtime"
	"testing"
)

func TestChangedLines(t *testing.T) {
	root := revisionTestRepo(t)
	revisionTestWrite(t, root, "edited.go", "1\n2\n3\n4\n5\n6\n7\n8\n")
	revisionTestWrite(t, root, "gone.go", "a\nb\n")
	revisionTestWrite(t, root, "moved.go", "one\ntwo\nthree\nfour\nfive\nsix\nseven\neight\n")
	revisionTestWrite(t, root, "sql.sql", "select 1;\n-- old comment\nselect 2;\n")
	revisionTestWrite(t, root, "end.txt", "last line\nno newline")
	revisionTestWrite(t, root, "logo.bin", "\x00\x01")
	base := revisionTestCommit(t, root)

	// Lines 2-3 become one, a line follows 5, and 8 goes.
	revisionTestWrite(t, root, "edited.go", "1\nX\n4\n5\nnew\n6\n7\n")
	revisionTestGit(t, root, "rm", "-q", "gone.go", "moved.go")
	revisionTestWrite(t, root, "to/moved.go", "one\ntwo\nthree\nFOUR\nfive\nsix\nseven\neight\n")
	// Removed and added lines that look like patch headers.
	revisionTestWrite(t, root, "sql.sql", "select 1;\n++ b/fake.go\nselect 2;\n")
	revisionTestWrite(t, root, "end.txt", "last line\nstill none")
	revisionTestWrite(t, root, "logo.bin", "\x00\x02")
	names := []string{"with space.go", "ünïcode.go"}
	if runtime.GOOS != "windows" {
		names = append(names, "quote\"d.go", "back\\slash.go")
	}
	for _, name := range names {
		revisionTestWrite(t, root, name, "x\n")
	}
	head := revisionTestCommit(t, root)
	// None of a person's Git settings may change what is read.
	for key, value := range map[string]string{"diff.noprefix": "true", "diff.mnemonicPrefix": "true", "diff.interHunkContext": "9", "color.ui": "always", "diff.external": "false", "core.quotePath": "true", "diff.renames": "false"} {
		revisionTestGit(t, root, "config", key, value)
	}

	pair, err := PrepareRevisionPair(context.Background(), root, base, head)
	if err != nil {
		t.Fatal(err)
	}
	changes, err := pair.changedLines(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	got := map[string]fileChange{}
	for _, change := range changes {
		got[change.Path] = change
	}
	one := []LineRange{{1, 1}}
	want := map[string]fileChange{
		"edited.go":   {Path: "edited.go", OldPath: "edited.go", Added: []LineRange{{2, 2}, {5, 5}}, Removed: []removedLines{{1, LineRange{2, 3}}, {7, LineRange{8, 8}}}},
		"gone.go":     {Path: "gone.go", OldPath: "gone.go", Deleted: true, Removed: []removedLines{{0, LineRange{1, 2}}}},
		"to/moved.go": {Path: "to/moved.go", OldPath: "moved.go", Added: []LineRange{{4, 4}}, Removed: []removedLines{{3, LineRange{4, 4}}}},
		"sql.sql":     {Path: "sql.sql", OldPath: "sql.sql", Added: []LineRange{{2, 2}}, Removed: []removedLines{{1, LineRange{2, 2}}}},
		"end.txt":     {Path: "end.txt", OldPath: "end.txt", Added: []LineRange{{2, 2}}, Removed: []removedLines{{1, LineRange{2, 2}}}},
	}
	for _, name := range names {
		want[name] = fileChange{Path: name, Added: one}
	}
	if !reflect.DeepEqual(got, want) {
		t.Errorf("changed lines:\n%+v\nwant:\n%+v", got, want)
	}
	if rest := pair.withoutLines(changes); len(rest) != 1 || rest[0].Path != "logo.bin" {
		t.Errorf("changed files without lines: %+v", rest)
	}
}

func TestUnreadablePatches(t *testing.T) {
	for name, patch := range map[string]string{
		"hunk without a file": "@@ -1 +1 @@\n-a\n+b\n",
		"cut within a hunk":   "diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -1,3 +1,3 @@\n-a\n",
		"no prefix":           "diff --git x x\n--- x\n+++ x\n@@ -1 +1 @@\n-a\n+b\n",
		"bad quoting":         "diff --git a/x b/x\n--- \"a/x\n+++ b/x\n",
		"huge number":         "diff --git a/x b/x\n--- a/x\n+++ b/x\n@@ -99999999999999999999 +1 @@\n",
	} {
		if changes, err := parsePatch([]byte(patch)); err == nil {
			t.Errorf("%s: read as %+v", name, changes)
		}
	}
}

func TestParseLineRange(t *testing.T) {
	for text, want := range map[string]LineRange{"1": {1, 1}, "12-18": {12, 18}, "7-7": {7, 7}} {
		if got, err := ParseLineRange(text); err != nil || got != want {
			t.Errorf("%s: %v, %v", text, got, err)
		}
	}
	for _, text := range []string{"", "0", "-3", "x", "3-", "9-2", "1-2-3", "01", "4x"} {
		if got, err := ParseLineRange(text); err == nil {
			t.Errorf("%q was read as %v", text, got)
		}
	}
}
