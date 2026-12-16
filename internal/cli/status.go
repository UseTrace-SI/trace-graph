package cli

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"time"

	"github.com/UseTrace-SI/trace-graph/internal/graph"
	"github.com/spf13/cobra"
)

// statusReport is the JSON form of the status command.
type statusReport struct {
	Protocol int    `json:"protocol"`
	Repo     string `json:"repo"`
	DB       string `json:"db"`
	// State is ready, stale, missing_index or unknown.
	State     string          `json:"state"`
	Freshness graph.Freshness `json:"freshness"`
}

// indexFreshness checks dbFile against the working tree of repo without
// creating or migrating the index.
func indexFreshness(ctx context.Context, repo, dbFile string) (graph.Freshness, error) {
	if _, err := os.Stat(dbFile); os.IsNotExist(err) {
		return graph.Freshness{State: graph.FreshnessMissing, Paths: []string{}, CheckedAt: time.Now().UnixMilli()}, nil
	} else if err != nil {
		return graph.Freshness{}, err
	}
	db, err := openReadIndex(ctx, dbFile)
	if err != nil {
		return graph.Freshness{}, err
	}
	defer db.Close()
	return graph.CheckFreshness(ctx, repo, db)
}

// freshnessState maps a freshness check to the status command's state.
func freshnessState(f graph.Freshness) string {
	if f.State == graph.FreshnessFresh {
		return "ready"
	}
	return f.State
}

func statusCmd() *cobra.Command {
	var asJSON bool
	var timeout time.Duration
	cmd := &cobra.Command{Use: "status", Short: "Report whether the index matches the working tree (ready, stale, missing_index or unknown)", Args: cobra.NoArgs, RunE: func(cmd *cobra.Command, _ []string) error {
		if timeout <= 0 || timeout > time.Minute {
			return fmt.Errorf("timeout must be between 0 and 1m")
		}
		ctx, cancel := context.WithTimeout(cmd.Context(), timeout)
		defer cancel()
		fresh, err := indexFreshness(ctx, repoPath, dbPath)
		if err != nil {
			return err
		}
		report := statusReport{Protocol: 1, Repo: repoPath, DB: dbPath, State: freshnessState(fresh), Freshness: fresh}
		if asJSON {
			return json.NewEncoder(cmd.OutOrStdout()).Encode(report)
		}
		w := cmd.OutOrStdout()
		switch report.State {
		case "ready":
			fmt.Fprintln(w, "ready: the index matches the working tree")
		case graph.FreshnessStale:
			if fresh.Changed+fresh.Added+fresh.Removed == 0 && fresh.Reason != "" {
				fmt.Fprintf(w, "stale: %s; run trace-graph refresh\n", fresh.Reason)
			} else {
				fmt.Fprintf(w, "stale: %d changed, %d added and %d removed source files since indexing; run trace-graph refresh\n", fresh.Changed, fresh.Added, fresh.Removed)
			}
			for _, path := range fresh.Paths {
				fmt.Fprintf(w, "  %s\n", path)
			}
		case graph.FreshnessMissing:
			fmt.Fprintln(w, "missing_index: run trace-graph refresh")
		default:
			fmt.Fprintf(w, "unknown: %s\n", fresh.Reason)
		}
		return nil
	}}
	cmd.Flags().BoolVar(&asJSON, "json", false, "emit protocol-1 JSON")
	cmd.Flags().DurationVar(&timeout, "timeout", 10*time.Second, "maximum time for the check (at most 1m); a check cut short reports unknown")
	return cmd
}
