package cli

import (
	"bytes"
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/UseTrace-SI/trace-graph/internal/graph"
	"github.com/UseTrace-SI/trace-graph/internal/store"
)

// syncBuffer lets the watch command write from its goroutine while the test
// reads the output, without a data race.
type syncBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.b.String()
}

func waitForOutput(t *testing.T, out *syncBuffer, what string, done func(string) bool) {
	t.Helper()
	deadline := time.Now().Add(20 * time.Second)
	for time.Now().Before(deadline) {
		if done(out.String()) {
			return
		}
		time.Sleep(5 * time.Millisecond)
	}
	t.Fatalf("timed out waiting for %s; output:\n%s", what, out.String())
}

func TestWatchDebounceCoalescesChanges(t *testing.T) {
	start := time.Unix(0, 0)
	d := watchDebounce{quiet: 100 * time.Millisecond}
	for _, tc := range []struct {
		signature string
		stale     bool
		at        time.Duration
		want      bool
	}{
		{"a", true, 0, false},                       // first observation starts the period
		{"a", true, 50 * time.Millisecond, false},   // still quiet
		{"b", true, 60 * time.Millisecond, false},   // a new change restarts it
		{"b", true, 120 * time.Millisecond, false},  // 60ms since b
		{"b", true, 160 * time.Millisecond, true},   // 100ms since b
		{"b", true, 170 * time.Millisecond, false},  // reset after re-indexing
		{"b", false, 200 * time.Millisecond, false}, // a fresh tree clears it
		{"b", true, 210 * time.Millisecond, false},  // and stale starts over
	} {
		if got := d.observe(tc.signature, tc.stale, start.Add(tc.at)); got != tc.want {
			t.Fatalf("observe(%q, %v, %s) = %v, want %v", tc.signature, tc.stale, tc.at, got, tc.want)
		}
		if tc.want {
			d.reset()
		}
	}
}

func TestAnalyzeWatchReindexesChangedFile(t *testing.T) {
	root, _ := filepath.EvalSymlinks(t.TempDir())
	path := filepath.Join(t.TempDir(), "graph.db")
	source := filepath.Join(root, "main.go")
	if err := os.WriteFile(source, []byte("package p\nfunc Alpha(){}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := &syncBuffer{}
	cmd := newRoot()
	cmd.SetOut(out)
	cmd.SetErr(out)
	cmd.SetContext(ctx)
	cmd.SetArgs([]string{"--repo", root, "--db", path, "analyze", "--watch", "--interval", "5ms", "--debounce", "10ms"})
	done := make(chan error, 1)
	go func() { done <- cmd.Execute() }()

	waitForOutput(t, out, "the initial index and the watch banner", func(s string) bool {
		return strings.Contains(s, "analyzed 1 symbols") && strings.Contains(s, "watching ")
	})
	// The source was written moments ago, inside the racy window; the watcher
	// must hash it, find it unchanged, and not re-index an idle tree.
	time.Sleep(100 * time.Millisecond)
	if got := strings.Count(out.String(), "analyzed "); got != 1 {
		t.Fatalf("idle watch re-indexed %d times:\n%s", got, out.String())
	}

	// The fake change: add a second declaration to the same file.
	if err := os.WriteFile(source, []byte("package p\nfunc Alpha(){}\nfunc Beta(){ Alpha() }\n"), 0600); err != nil {
		t.Fatal(err)
	}
	waitForOutput(t, out, "the debounced re-index", func(s string) bool {
		return strings.Contains(s, "analyzed 2 symbols")
	})

	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatalf("watch did not shut down cleanly: %v", err)
		}
	case <-time.After(10 * time.Second):
		t.Fatal("watch did not stop after cancellation")
	}
	if !strings.Contains(out.String(), "stopped watching") {
		t.Fatalf("missing shutdown message:\n%s", out.String())
	}
	// The re-index was committed before shutdown.
	if got := string(runContextCLI(t, root, path, "query", "Beta")); !strings.Contains(got, "Beta") {
		t.Fatalf("watched index is missing the new symbol: %s", got)
	}
}

func TestWatchDebounceZeroTriggersImmediately(t *testing.T) {
	start := time.Unix(0, 0)
	d := watchDebounce{quiet: 0}
	// With --debounce 0s, the first stale observation triggers immediately
	// without waiting an extra interval.
	if !d.observe("sig-1", true, start) {
		t.Fatal("quiet=0 did not trigger immediately on first stale signature")
	}
	d.reset()
	if d.observe("sig-1", false, start.Add(time.Millisecond)) {
		t.Fatal("fresh state should not trigger")
	}
}

func TestWatchSignatureChangesOnRepeatedSameFileEdit(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	file := filepath.Join(root, "main.go")
	if err := os.WriteFile(file, []byte("package p\nfunc Alpha() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	fresh := graph.Freshness{State: graph.FreshnessStale, Changed: 1, Paths: []string{"main.go"}}
	sig1 := watchSignature(root, fresh)

	// Same file, same byte length, edited again immediately: signature must change
	// so the debounce window restarts.
	if err := os.WriteFile(file, []byte("package p\nfunc Bravo() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	sig2 := watchSignature(root, fresh)
	if sig1 == sig2 {
		t.Fatalf("watchSignature stayed identical across same-file edits: %q", sig1)
	}
}

func TestAnalyzeWatchRebuildsOnFreshnessMissing(t *testing.T) {
	root, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	dbFile := filepath.Join(t.TempDir(), "graph.db")
	if err := os.WriteFile(filepath.Join(root, "main.go"), []byte("package p\nfunc Alpha() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(dbFile)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := graph.AnalyzeRepo(root, db); err != nil {
		t.Fatal(err)
	}
	// Clear repo_state so CheckFreshness reports FreshnessMissing.
	if _, err := db.Exec("DELETE FROM repo_state WHERE repo=?", root); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	out := &syncBuffer{}
	done := make(chan error, 1)
	go func() {
		done <- runAnalyzeWatch(ctx, db, root, 5*time.Millisecond, 0, out, out)
	}()

	waitForOutput(t, out, "rebuild on FreshnessMissing", func(s string) bool {
		return strings.Contains(s, "analyzed ")
	})
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("watch exit: %v", err)
	}
	fresh, err := graph.CheckFreshness(context.Background(), root, db)
	if err != nil || fresh.State != graph.FreshnessFresh {
		t.Fatalf("expected fresh index after FreshnessMissing rebuild, got %+v err=%v", fresh, err)
	}
}
