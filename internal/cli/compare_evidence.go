package cli

import (
	"cmp"
	"context"
	"database/sql"
	"encoding/json"
	"fmt"
	"io"
	"slices"
	"time"

	"github.com/UseTrace-SI/trace-graph/internal/graph"
)

const maxEvidenceChanges = 24
const maxEvidenceCallers = 6

type revisionCaller struct {
	File string `json:"file"`
	Name string `json:"name"`
	Line int    `json:"line"`
}

type revisionEvidenceSide struct {
	File             string            `json:"file"`
	Name             string            `json:"name"`
	Line             int               `json:"line"`
	Callers          []revisionCaller  `json:"callers"`
	CallersTruncated bool              `json:"callers_truncated"`
	Upstream         *revisionUpstream `json:"upstream,omitempty"`
	symbol           codeSymbol
}

type revisionEvidenceChange struct {
	Kind string                `json:"kind"`
	File string                `json:"file"`
	Name string                `json:"name"`
	Base *revisionEvidenceSide `json:"base,omitempty"`
	Head *revisionEvidenceSide `json:"head,omitempty"`
	Move *revisionEvidenceMove `json:"file_move,omitempty"`
}

type revisionEvidenceMove struct {
	To                string  `json:"-"`
	Evidence          string  `json:"evidence"`
	SimilarityPercent float64 `json:"similarity_percent"`
}

func writeRevisionEvidence(ctx context.Context, out io.Writer, pair *graph.RevisionPair, baseDB, headDB *sql.DB,
	baseStats, headStats graph.RevisionStats, differences []symbolChange, moves map[string]revisionEvidenceMove, editedRenameStatus string,
	callTargets *revisionCallTargetChanges) error {
	ranked, omitted, err := selectRevisionEvidence(ctx, baseDB, headDB, differences)
	if err != nil {
		return err
	}
	changes := make([]revisionEvidenceChange, 0, len(ranked))
	for _, difference := range ranked {
		change := revisionEvidenceChange{Kind: difference.Kind, File: difference.File, Name: difference.Name}
		if difference.Kind != "ambiguous" {
			var err error
			change.Base, err = directRevisionCallers(ctx, baseDB, difference.Before)
			if err != nil {
				return fmt.Errorf("reading base callers: %w", err)
			}
			change.Head, err = directRevisionCallers(ctx, headDB, difference.After)
			if err != nil {
				return fmt.Errorf("reading head callers: %w", err)
			}
			if change.Base != nil && change.Head != nil {
				if move, ok := moves[change.Base.File]; ok && change.Head.File == move.To {
					change.Move = &move
				}
			}
		}
		changes = append(changes, change)
	}
	baseCoverage, err := revisionCallCoverageFor(ctx, baseDB)
	if err != nil {
		return fmt.Errorf("counting base calls: %w", err)
	}
	headCoverage, err := revisionCallCoverageFor(ctx, headDB)
	if err != nil {
		return fmt.Errorf("counting head calls: %w", err)
	}
	upstreamCtx, cancel := context.WithTimeout(ctx, 3*time.Second)
	defer cancel()
	partial, err := addRevisionUpstream(upstreamCtx, baseDB, headDB, changes)
	if err != nil {
		return fmt.Errorf("reading upstream paths: %w", err)
	}
	report := map[string]any{
		"protocol": 1, "status": "ready", "source_mode": "local_git_objects", "evidence": "direct_static_calls",
		"repo": repoPath, "base_commit": pair.BaseCommit, "head_commit": pair.HeadCommit, "policy_hash": pair.PolicyHash,
		"analyzer": graph.Capabilities().Analyzer, "base_files": baseStats.Files, "head_files": headStats.Files,
		"changes": changes, "omitted_changes": omitted,
		"base_call_coverage": baseCoverage, "head_call_coverage": headCoverage,
		"base_go_types": baseStats.GoTypes, "head_go_types": headStats.GoTypes,
		"upstream_depth": revisionUpstreamDepth, "upstream_partial": partial,
	}
	if pair.ReviewPolicyCommit != "" {
		report["review_policy_commit"] = pair.ReviewPolicyCommit
	}
	if editedRenameStatus != "" {
		report["edited_rename_status"] = editedRenameStatus
	}
	if callTargets != nil {
		report["call_target_changes"] = callTargets
	}
	output := compareBuffer{limit: 1 << 20}
	if err := json.NewEncoder(&output).Encode(report); err != nil {
		// Large path names can exhaust the transport budget. Keep the original
		// direct call evidence rather than failing solely on added path detail.
		for _, change := range changes {
			for _, side := range []*revisionEvidenceSide{change.Base, change.Head} {
				if side != nil {
					side.Upstream = nil
				}
			}
		}
		report["upstream_partial"] = true
		output = compareBuffer{limit: 1 << 20}
		if err := json.NewEncoder(&output).Encode(report); err != nil {
			return err
		}
	}
	if err := ctx.Err(); err != nil {
		return err
	}
	_, err = out.Write(output.data)
	return err
}

func selectRevisionEvidence(ctx context.Context, baseDB, headDB *sql.DB, differences []symbolChange) ([]symbolChange, int, error) {
	// Line shifts alone do not change a symbol's signature or source.
	differences = slices.DeleteFunc(differences, func(change symbolChange) bool { return change.Kind == "moved" })
	priority := map[string]int{"removed": 0, "signature_changed": 1, "renamed": 2, "source_changed": 3, "added": 4, "file_moved": 5, "ambiguous": 6, "unverified": 7}
	if len(differences) <= maxEvidenceChanges {
		slices.SortStableFunc(differences, func(a, b symbolChange) int { return cmp.Compare(priority[a.Kind], priority[b.Kind]) })
		return differences, 0, nil
	}
	baseCallers, err := revisionCallerFiles(ctx, baseDB)
	if err != nil {
		return nil, 0, fmt.Errorf("ranking base review evidence: %w", err)
	}
	headCallers, err := revisionCallerFiles(ctx, headDB)
	if err != nil {
		return nil, 0, fmt.Errorf("ranking head review evidence: %w", err)
	}
	type evidenceRank struct {
		change      symbolChange
		callerFiles int
		fileRound   int
	}
	ranked := make([]evidenceRank, 0, len(differences))
	for _, change := range differences {
		var before, after int
		if len(change.Before) == 1 {
			before = baseCallers[change.Before[0].ID]
		}
		if len(change.After) == 1 {
			after = headCallers[change.After[0].ID]
		}
		ranked = append(ranked, evidenceRank{change: change, callerFiles: max(before, after)})
	}
	slices.SortStableFunc(ranked, func(a, b evidenceRank) int {
		return cmp.Compare(b.callerFiles, a.callerFiles)
	})
	// Give each changed file a turn within the same kind of change. For
	// that file, show its symbol reached from the most caller files first.
	type fileTier struct{ file, kind string }
	nextRound := make(map[fileTier]int)
	for i := range ranked {
		key := fileTier{ranked[i].change.File, ranked[i].change.Kind}
		ranked[i].fileRound = nextRound[key]
		nextRound[key]++
	}
	slices.SortStableFunc(ranked, func(a, b evidenceRank) int {
		return cmp.Or(cmp.Compare(priority[a.change.Kind], priority[b.change.Kind]), cmp.Compare(a.fileRound, b.fileRound))
	})
	for i := range maxEvidenceChanges {
		differences[i] = ranked[i].change
	}
	return differences[:maxEvidenceChanges], len(differences) - maxEvidenceChanges, nil
}

func revisionCallerFiles(ctx context.Context, db *sql.DB) (map[string]int, error) {
	rows, err := db.QueryContext(ctx, `
		SELECT t.to_id,COUNT(DISTINCT r.file)
		FROM relations r JOIN relation_targets t ON t.relation_id=r.id
		WHERE r.repo=? AND r.kind='call' AND t.to_id IS NOT NULL
		GROUP BY t.to_id`, repoPath)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	counts := make(map[string]int)
	for rows.Next() {
		var ID string
		var count int
		if err := rows.Scan(&ID, &count); err != nil {
			return nil, err
		}
		counts[ID] = count
	}
	return counts, rows.Err()
}

func directRevisionCallers(ctx context.Context, db *sql.DB, symbols []snapshotSymbol) (*revisionEvidenceSide, error) {
	if len(symbols) != 1 {
		return nil, nil
	}
	s := symbols[0]
	side := &revisionEvidenceSide{File: s.File, Name: s.Name, Line: s.Line, Callers: []revisionCaller{}, symbol: s.codeSymbol}
	rows, err := db.QueryContext(ctx, `
		SELECT DISTINCT r.file,s.name,r.line FROM relation_targets t
		CROSS JOIN relations r ON r.id=t.relation_id
		CROSS JOIN symbols s ON s.id=t.from_id AND s.repo=r.repo
		WHERE t.to_id=? AND r.repo=? AND r.kind='call'
		ORDER BY r.file,r.line,s.name LIMIT ?`, s.ID, repoPath, maxEvidenceCallers+1)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		if len(side.Callers) == maxEvidenceCallers {
			side.CallersTruncated = true
			break
		}
		var caller revisionCaller
		if err := rows.Scan(&caller.File, &caller.Name, &caller.Line); err != nil {
			return nil, err
		}
		side.Callers = append(side.Callers, caller)
	}
	return side, rows.Err()
}
