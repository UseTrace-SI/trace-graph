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
