package graph

import (
	"context"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	"github.com/UseTrace-SI/trace-graph/internal/store"
)

func TestBoundedIndexKeepsPriorGeneration(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(dir, "g.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err = os.WriteFile(filepath.Join(dir, "main.go"), []byte("package main\nfunc Keep(){}"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err = AnalyzeRepo(dir, db); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = AnalyzeRepoContext(ctx, dir, db); err == nil {
		t.Fatal("cancelled index succeeded")
	}
	var n int
	if err = db.QueryRow("SELECT count(*) FROM symbols WHERE name='Keep'").Scan(&n); err != nil || n != 1 {
		t.Fatalf("prior generation damaged: %d %v", n, err)
	}
}

// A source over the size limit is left out with a warning; it must not stop
// the rest of the repository from being indexed.
func TestOversizedSourceIsSkippedWithWarning(t *testing.T) {
	dir := t.TempDir()
	db, err := store.Open(filepath.Join(t.TempDir(), "g.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	ctx := context.Background()
	write := func(name, text string, size int64) {
		t.Helper()
		path := filepath.Join(dir, name)
		if err := os.WriteFile(path, []byte(text), 0600); err != nil {
			t.Fatal(err)
		}
		if size > 0 {
			if err := os.Truncate(path, size); err != nil {
				t.Fatal(err)
			}
		}
	}
	check := func(step string, wantAnalyzed int, wantWarnings []string, wantSymbols string) {
		t.Helper()
		report, err := AnalyzeRepoReport(ctx, dir, db)
		if err != nil {
			t.Fatalf("%s: %v", step, err)
		}
		if report.Analyzed != wantAnalyzed {
			t.Errorf("%s: analyzed %d, want %d", step, report.Analyzed, wantAnalyzed)
		}
		warned := []string{}
		for _, w := range report.Warnings {
			warned = append(warned, w.Path)
			if !strings.Contains(w.Warning, "exceeds 8 MiB") {
				t.Errorf("%s: warning %q does not name the limit", step, w.Warning)
			}
		}
		if strings.Join(warned, ",") != strings.Join(wantWarnings, ",") {
			t.Errorf("%s: warned %v, want %v", step, warned, wantWarnings)
		}
		var symbols string
		if err := db.QueryRow("SELECT COALESCE(group_concat(name),'') FROM (SELECT name FROM symbols WHERE name IN ('Keep','Large','big') ORDER BY name)").Scan(&symbols); err != nil || symbols != wantSymbols {
			t.Errorf("%s: symbols %q, want %q (%v)", step, symbols, wantSymbols, err)
		}
		if fresh, err := CheckFreshness(ctx, dir, db); err != nil || fresh.State != FreshnessFresh {
			t.Errorf("%s: freshness %+v %v", step, fresh, err)
		}
	}
	const over = 8<<20 + 1
	write("main.go", "package main\nfunc Keep(){}\n", 0)
	write("large.go", "package main\nfunc Large(){}\n", over)
	write("large.js", "function big(){}\n", over)
	check("first index", 3, []string{"large.go", "large.js"}, "Keep")
	check("unchanged", 0, []string{"large.go", "large.js"}, "Keep")
	write("large.go", "package main\nfunc Large(){}\n", 0)
	write("large.js", "function big(){}\n", 0)
	check("shrunk", 2, nil, "Keep,Large,big")
	write("large.go", "package main\nfunc Large(){}\n", over)
	check("grown", 1, []string{"large.go"}, "Keep,big")
	// The limit itself is still accepted.
	write("large.go", "package main\nfunc Large(){}\n//"+strings.Repeat("x", over-1-30), 0)
	check("at the limit", 1, nil, "Keep,Large,big")
}

func TestMaskSpansLinearTimeAndBoundedMemoryOnLargeToken(t *testing.T) {
	// Previously maskSpans appended one byte at a time via word += string(c),
	// causing O(N^2) CPU and memory on a long identifier token.
	const tokenLen = 2 * 1024 * 1024 // 2 MiB single identifier
	large := strings.Repeat("a", tokenLen) + " / 2\nreturn /'not-a-string'/\n"
	for _, lang := range []string{"javascript", "python"} {
		runtime.GC()
		var before, after runtime.MemStats
		runtime.ReadMemStats(&before)
		start := time.Now()
		masked, _ := maskSpans(lang, large, false, false)
		elapsed := time.Since(start)
		runtime.ReadMemStats(&after)
		if len(masked) != len(large) {
			t.Fatalf("%s: masked length %d != %d", lang, len(masked), len(large))
		}
		// O(N) should take a few milliseconds and allocate ~3x input size (not gigabytes).
		if elapsed > 5*time.Second {
			t.Fatalf("%s: maskSpans took %s on 2 MiB token (suspected quadratic blowup)", lang, elapsed)
		}
		if delta := after.TotalAlloc - before.TotalAlloc; delta > 64<<20 {
			t.Fatalf("%s: maskSpans allocated %d bytes on 2 MiB token (suspected quadratic blowup)", lang, delta)
		}
		if lang == "javascript" && strings.Contains(masked, "not-a-string") {
			t.Fatalf("javascript regex after return was not masked")
		}
	}

	// Verify regex-after-keyword vs division remains accurate across whitespace/ASI.
	js := "const x = 1\nreturn /a'b/\nconst y = x / 2 // keep\n"
	masked, _ := maskSpans("javascript", js, false, false)
	if strings.Contains(masked, "a'b") {
		t.Fatalf("regex literal after newline+return was not masked: %q", masked)
	}
	if !strings.Contains(masked, "const y = x / 2") {
		t.Fatalf("division was wrongly masked: %q", masked)
	}
}
