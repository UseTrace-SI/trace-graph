package cli

import (
	"context"
	"database/sql"
	"path"
	"slices"
	"strings"

	"github.com/UseTrace-SI/trace-graph/internal/graph"
)

const maxConfigCallFiles = 16
const maxConfigCallChanges = 16

type revisionCallTargetChange struct {
	Caller revisionCaller  `json:"caller"`
	Base   *revisionCaller `json:"base_target"`
	Head   *revisionCaller `json:"head_target"`
}

type revisionCallTargetChanges struct {
	ConfigFiles []string                   `json:"config_files"`
	Changes     []revisionCallTargetChange `json:"changes"`
	Truncated   bool                       `json:"truncated,omitempty"`
}

type revisionObservedCall struct {
	caller revisionCaller
	target revisionCaller
}

func compareConfigCallTargets(ctx context.Context, pair *graph.RevisionPair, baseDB, headDB *sql.DB,
	baseStats, headStats graph.RevisionStats, selected []string) (*revisionCallTargetChanges, error) {
	configs := pair.IsolatedTypeScriptConfigChanges(baseStats, headStats, maxConfigCallFiles)
	if len(configs) == 0 {
		return nil, nil
	}
	for _, config := range configs {
		if len(selected) > 0 && !slices.Contains(selected, config) {
			return nil, nil
		}
	}
	previous := map[string]revisionObservedCall{}
	if err := readRevisionObservedCalls(ctx, baseDB, func(id string, call revisionObservedCall) bool {
		previous[id] = call
		return true
	}); err != nil {
		return nil, err
	}
	out := &revisionCallTargetChanges{ConfigFiles: configs}
	err := readRevisionObservedCalls(ctx, headDB, func(id string, call revisionObservedCall) bool {
		before, ok := previous[id]
		if !ok || before.caller != call.caller || before.target == call.target {
			return true
		}
		if len(out.Changes) == maxConfigCallChanges {
			out.Truncated = true
			return false
		}
		change := revisionCallTargetChange{Caller: call.caller}
		if before.target.File != "" {
			change.Base = &before.target
		}
		if call.target.File != "" {
			change.Head = &call.target
		}
		out.Changes = append(out.Changes, change)
		return true
	})
	if err != nil || len(out.Changes) == 0 {
		return nil, err
	}
	return out, nil
}

func readRevisionObservedCalls(ctx context.Context, db *sql.DB, visit func(string, revisionObservedCall) bool) error {
	rows, err := db.QueryContext(ctx, `
		SELECT r.id,r.file,s.name,r.line,COALESCE(d.file,''),COALESCE(d.name,''),COALESCE(d.line,0)
		FROM relations r JOIN relation_targets t ON t.relation_id=r.id
		JOIN symbols s ON s.id=t.from_id AND s.repo=r.repo
		LEFT JOIN symbols d ON d.id=t.to_id AND d.repo=r.repo
		WHERE r.repo=? AND r.kind='call' AND substr(t.hint,1,8)='lexcall'||char(31)
		ORDER BY r.file,r.line,r.id`, repoPath)
	if err != nil {
		return err
	}
	defer rows.Close()
	for rows.Next() {
		var id string
		var call revisionObservedCall
		if err := rows.Scan(&id, &call.caller.File, &call.caller.Name, &call.caller.Line, &call.target.File, &call.target.Name, &call.target.Line); err != nil {
			return err
		}
		switch strings.ToLower(path.Ext(call.caller.File)) {
		case ".ts", ".tsx", ".mts", ".cts", ".js", ".jsx", ".mjs", ".cjs":
			if !visit(id, call) {
				return nil
			}
		}
	}
	return rows.Err()
}
