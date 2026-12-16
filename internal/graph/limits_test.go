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
	f, err := os.Create(filepath.Join(dir, "large.go"))
	if err != nil {
		t.Fatal(err)
	}
	err = f.Truncate(8*1024*1024 + 1)
	f.Close()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = AnalyzeRepo(dir, db); err == nil {
		t.Fatal("oversized source accepted")
	}
	var n int
	if err = db.QueryRow("SELECT count(*) FROM symbols WHERE name='Keep'").Scan(&n); err != nil || n != 1 {
		t.Fatalf("prior generation damaged: %d %v", n, err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	cancel()
	if _, err = AnalyzeRepoContext(ctx, dir, db); err == nil {
		t.Fatal("cancelled index succeeded")
	}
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
