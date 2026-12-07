package cli

import (
	"context"
	"database/sql"
	"fmt"
	"io"
	"os"
	"os/signal"
	"strings"
	"syscall"
	"time"

	"github.com/UseTrace-SI/trace-graph/internal/graph"
)

// watchDebounce coalesces a burst of edits into one re-index. It reports true
// only when the same stale signature has been observed for the whole quiet
// period; a fresh tree or a different signature restarts the period.
type watchDebounce struct {
	signature string
	since     time.Time
	quiet     time.Duration
}

func (d *watchDebounce) observe(signature string, stale bool, now time.Time) bool {
	if !stale {
		d.reset()
		return false
	}
	if signature != d.signature {
		d.signature, d.since = signature, now
		return false
	}
	return now.Sub(d.since) >= d.quiet
}

func (d *watchDebounce) reset() { d.signature, d.since = "", time.Time{} }

// watchSignature identifies one stale state of the working tree. Counts and
// the listed paths change when files keep changing, which restarts the
// debounce period.
func watchSignature(f graph.Freshness) string {
	return fmt.Sprintf("%d/%d/%d/%s", f.Changed, f.Added, f.Removed, strings.Join(f.Paths, ","))
}

// watchContext stops on Ctrl-C or SIGTERM.
func watchContext(parent context.Context) (context.Context, context.CancelFunc) {
	return signal.NotifyContext(parent, os.Interrupt, syscall.SIGTERM)
}

// runAnalyzeWatch keeps the index current until ctx is canceled by Ctrl-C or
// SIGTERM. It polls the same working-tree inventory indexing uses, waits for a
// change to stay quiet for debounce, then re-indexes incrementally. A failed
// re-index is reported and retried after the next quiet period; the previous
// generation stays intact.
func runAnalyzeWatch(ctx context.Context, db *sql.DB, repo string, interval, debounce time.Duration, out, errOut io.Writer) error {
	fmt.Fprintf(out, "watching %s for changes (every %s, debounce %s); press Ctrl-C to stop\n", repo, interval, debounce)
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	wait := watchDebounce{quiet: debounce}
	for {
		select {
		case <-ctx.Done():
			fmt.Fprintln(out, "stopped watching")
			return nil
		case now := <-ticker.C:
			fresh, err := graph.CheckFreshness(ctx, repo, db)
			if err != nil {
				if ctx.Err() != nil {
					continue // the next iteration reports the clean shutdown
				}
				fmt.Fprintf(errOut, "warning: checking for changes: %v\n", err)
				continue
			}
			if !wait.observe(watchSignature(fresh), fresh.State == graph.FreshnessStale, now) {
				continue
			}
			report, err := graph.AnalyzeRepoReport(ctx, repo, db)
			wait.reset()
			if err != nil {
				if ctx.Err() != nil {
					continue
				}
				fmt.Fprintf(errOut, "warning: re-index failed: %v\n", err)
				continue
			}
			printAnalyzeReport(out, errOut, report)
		}
	}
}
