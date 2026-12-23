package cli

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/UseTrace-SI/trace-graph/internal/graph"
	"github.com/UseTrace-SI/trace-graph/internal/store"
	"github.com/spf13/cobra"
)

// testsReport is the protocol-1 answer of trace-graph tests.
type testsReport struct {
	Protocol int    `json:"protocol"`
	Repo     string `json:"repo"`
	// BaseCommit and HeadCommit are set when a revision was read from Git;
	// otherwise the answer describes the project index.
	BaseCommit string `json:"base_commit,omitempty"`
	HeadCommit string `json:"head_commit,omitempty"`
	IndexedAt  int64  `json:"indexed_at,omitempty"`
	Depth      int    `json:"depth"`
	*graph.RelevantTests
	Analysis graph.Analysis `json:"analysis"`
	// Freshness compares the index with the checkout. A committed revision
	// needs no such comparison.
	Freshness *graph.Freshness `json:"freshness,omitempty"`
}

func testsCmd() *cobra.Command {
	var base, rev string
	var depth int
	var jsonOutput bool
	cmd := &cobra.Command{Use: "tests [FILE:LINE[-LINE]]... [--base REF] [--rev REF]", Short: "List the tests that can reach changed code, and why",
		Long: "Finds the declarations at the given lines, or changed since --base, follows who calls them and lists the tests at the end of those chains. " +
			"Each test says what connects it: a call resolved by types or an import, a possible implementation of an interface, a file name, or only an equal name.\n\n" +
			"A listed test can reach the code. Whether it ran, and which lines it ran, is not known here.\n\n" +
			"With --base or --rev the answer comes from committed files and leaves the checkout and the index alone. Otherwise it comes from the index.",
		Example:      "  trace-graph tests --base main\n  trace-graph tests internal/billing/retry.go:42\n  trace-graph tests src/retry.ts:10-24 --rev HEAD~1 --json",
		SilenceUsage: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			if depth < 1 || depth > 10 {
				return errors.New("--depth must be 1–10")
			}
			if base == "" && len(args) == 0 {
				return errors.New("name the code: FILE:LINE, or --base REF for everything changed since a commit")
			}
			if base != "" && len(args) > 0 {
				return errors.New("use either FILE:LINE or --base")
			}
			lines, err := parseLineArguments(args)
			if err != nil {
				return err
			}
			ctx, cancel := context.WithTimeout(cmd.Context(), 2*time.Minute)
			defer cancel()
			var report *testsReport
			if base != "" || rev != "" {
				report, err = testsAtRevision(ctx, base, rev, lines, depth)
			} else {
				report, err = testsInIndex(ctx, lines, depth)
			}
			if err != nil {
				return err
			}
			if jsonOutput {
				return json.NewEncoder(cmd.OutOrStdout()).Encode(report)
			}
			return writeTests(cmd.OutOrStdout(), report)
		}}
	cmd.Flags().StringVar(&base, "base", "", "find the tests for everything changed since this commit")
	cmd.Flags().StringVar(&rev, "rev", "", "read this commit instead of the index (with --base, default HEAD)")
	cmd.Flags().IntVar(&depth, "depth", 5, "how many calls away a test may be (1–10)")
	cmd.Flags().BoolVar(&jsonOutput, "json", false, "emit a protocol-1 JSON report")
	return cmd
}

func parseLineArguments(args []string) (map[string][]graph.LineRange, error) {
	lines := map[string][]graph.LineRange{}
	for _, arg := range args {
		at := strings.LastIndexByte(arg, ':')
		if at <= 0 {
			return nil, fmt.Errorf("%q names no line; use FILE:LINE or FILE:START-END", arg)
		}
		file, err := repositoryPath(arg[:at])
		if err != nil {
			return nil, err
		}
		r, err := graph.ParseLineRange(arg[at+1:])
		if err != nil {
			return nil, err
		}
		lines[file] = append(lines[file], r)
	}
	return lines, nil
}

func testsAtRevision(ctx context.Context, base, rev string, lines map[string][]graph.LineRange, depth int) (*testsReport, error) {
	if rev == "" {
		rev = "HEAD"
	}
	from := base
	if from == "" {
		from = rev
	}
	pair, err := graph.PrepareRevisionPair(ctx, repoPath, from, rev)
	if err != nil {
		return nil, err
	}
	db, err := store.Open(":memory:")
	if err != nil {
		return nil, err
	}
	defer db.Close()
	if _, err := pair.AnalyzeForTests(ctx, "head", db); err != nil {
		return nil, err
	}
	report := &testsReport{Protocol: 1, Repo: repoPath, HeadCommit: pair.HeadCommit, Depth: depth, Analysis: graph.Capabilities()}
	if base != "" {
		report.BaseCommit = pair.BaseCommit
		report.RelevantTests, err = pair.TestsForChange(ctx, db, depth)
	} else {
		report.RelevantTests, err = graph.TestsForLines(ctx, db, repoPath, pair.HeadSource(ctx), lines, depth)
	}
	return report, err
}

func testsInIndex(ctx context.Context, lines map[string][]graph.LineRange, depth int) (*testsReport, error) {
	db, err := readIndex(ctx)
	if err != nil {
		return nil, err
	}
	defer db.Close()
	report, err := testsFromDB(ctx, db, repoPath, lines, depth)
	if err != nil {
		return nil, err
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	fresh, err := graph.CheckFreshness(ctx, repoPath, db)
	if err != nil {
		fresh.State, fresh.Reason = graph.FreshnessUnknown, err.Error()
	}
	report.Freshness = &fresh
	return report, nil
}

func testsFromDB(ctx context.Context, db *sql.DB, repo string, lines map[string][]graph.LineRange, depth int) (*testsReport, error) {
	report := &testsReport{Protocol: 1, Repo: repo, Depth: depth, Analysis: graph.Capabilities()}
	if err := db.QueryRowContext(ctx, "SELECT indexed_at FROM repo_state WHERE repo=?", repo).Scan(&report.IndexedAt); err != nil {
		return nil, fmt.Errorf("index unavailable; run trace-graph refresh: %w", err)
	}
	read, done, err := workingSource(repo)
	if err != nil {
		return nil, err
	}
	defer done()
	for file := range lines {
		source, ok, err := read(file)
		if err != nil {
			return nil, err
		}
		if !ok {
			return nil, fmt.Errorf("%s is not a readable file of this repository", file)
		}
		if _, supported := graph.FileLanguage(file); supported {
			if err := graph.CheckIndexedFile(ctx, db, repo, file, source); err != nil {
				return nil, err
			}
		}
	}
	report.RelevantTests, err = graph.TestsForLines(ctx, db, repo, read, lines, depth)
	return report, err
}

// workingSource reads files of the checkout without leaving it.
func workingSource(repo string) (graph.SourceReader, func(), error) {
	root, err := os.OpenRoot(repo)
	if err != nil {
		return nil, nil, err
	}
	return func(file string) ([]byte, bool, error) {
		info, err := root.Lstat(filepath.FromSlash(file))
		if err != nil || !info.Mode().IsRegular() || info.Size() > 8<<20 {
			return nil, false, nil
		}
		data, err := root.ReadFile(filepath.FromSlash(file))
		if err != nil {
			return nil, false, err
		}
		return data, true, nil
	}, func() { root.Close() }, nil
}

func writeTests(out io.Writer, report *testsReport) error {
	var b strings.Builder
	where := "the index"
	if report.HeadCommit != "" {
		where = report.HeadCommit[:12]
	}
	fmt.Fprintf(&b, "Tests that can reach the changed code, from %s:\n", where)
	if fresh := report.Freshness; fresh != nil && fresh.State == graph.FreshnessStale {
		b.WriteString("Other files changed since the index was made, so callers may be missing. Run trace-graph refresh.\n")
	}
	names := map[string]graph.CandidateTest{}
	for _, test := range report.Tests {
		names[test.ID] = test
	}
	for _, code := range report.Changed {
		name := code.Name
		if name == "" {
			name = "code outside any declaration"
		}
		fmt.Fprintf(&b, "\n%s:%d  %s", code.File, code.Line, name)
		if code.CallerCount > 0 {
			fmt.Fprintf(&b, "  (%s)", plural(code.CallerCount, "caller"))
		}
		b.WriteString("\n")
		if code.Calls == "none" {
			fmt.Fprintf(&b, "  Calls in %s are not read, so no test can be found this way.\n", code.Language)
		}
		for i, link := range code.Tests {
			if i == 10 {
				fmt.Fprintf(&b, "  and %d more\n", code.TestCount-i)
				break
			}
			test := names[link.Test]
			at := test.File
			if test.Line > 0 {
				at = fmt.Sprintf("%s:%d", test.File, test.Line)
			}
			fmt.Fprintf(&b, "  %-7s  %s  %s\n           %s\n", link.Evidence, at, test.Name, link.How)
		}
		if len(code.Tests) == 0 && code.Calls != "none" {
			b.WriteString("  No test found.\n")
		}
		if code.UnknownCalls > 0 {
			fmt.Fprintf(&b, "  %s of this name could not be followed.\n", plural(code.UnknownCalls, "call"))
		}
		if code.More {
			fmt.Fprintf(&b, "  Callers more than %s away were not followed.\n", plural(report.Depth, "call"))
		}
	}
	for _, ref := range report.Removed {
		fmt.Fprintf(&b, "\n%s:%d  %s was removed\n", ref.File, ref.Line, ref.Name)
	}
	for _, skipped := range report.Skipped {
		fmt.Fprintf(&b, "\n%s  not analyzed: %s\n", skipped.File, strings.ReplaceAll(skipped.Reason, "_", " "))
	}
	if len(report.Changed)+len(report.Removed)+len(report.Skipped) == 0 {
		b.WriteString("\nNo code changed.\n")
	}
	_, err := io.WriteString(out, b.String())
	return err
}

func plural(n int, noun string) string {
	if n == 1 {
		return "1 " + noun
	}
	return fmt.Sprintf("%d %ss", n, noun)
}
