package graph

import (
	"bytes"
	"context"
	"fmt"
	"strings"
	"unicode/utf8"
)

const (
	editedRenameMaxFiles  = 512
	editedRenameMaxBytes  = 16 << 20
	editedRenameMaxChecks = 6_000_000
	editedRenameMaxLines  = 200_000
	editedRenameMinScore  = 7000
	editedRenameMinMargin = 1000
)

type EditedFileRename struct {
	From              string  `json:"from"`
	To                string  `json:"to"`
	BeforeHash        string  `json:"before_hash"`
	AfterHash         string  `json:"after_hash"`
	SimilarityPercent float64 `json:"similarity_percent"`
}

type EditedFileRenameAmbiguity struct {
	From              string  `json:"from"`
	BestTo            string  `json:"best_to"`
	SimilarityPercent float64 `json:"similarity_percent"`
	Reason            string  `json:"reason"`
}

type EditedFileRenameReport struct {
	Status      string                      `json:"status"`
	Moves       []EditedFileRename          `json:"moves"`
	Ambiguities []EditedFileRenameAmbiguity `json:"ambiguities"`
}

type editedRenameCandidate struct {
	source    revisionSource
	entry     revisionEntry
	duplicate bool
	lines     map[string]int
	codeBytes int
}

func editedRemainingSources(tree revision, own, other RevisionStats, paired map[string]bool) []editedRenameCandidate {
	key := func(s revisionSource) string { return s.extension + "\x00" + s.hash }
	ownCounts, otherCounts := map[string]int{}, map[string]int{}
	remaining := map[string]revisionSource{}
	for _, s := range own.sources {
		ownCounts[key(s)]++
		if !other.paths[s.file] && !paired[s.file] {
			remaining[s.file] = s
		}
	}
	for _, s := range other.sources {
		otherCounts[key(s)]++
	}
	var candidates []editedRenameCandidate
	for _, e := range tree.entries {
		if s, ok := remaining[e.file]; ok {
			candidateKey := key(s)
			candidates = append(candidates, editedRenameCandidate{
				source: s, entry: e, duplicate: ownCounts[candidateKey] > 1 || otherCounts[candidateKey] > 0,
			})
		}
	}
	return candidates
}

func readEditedRenameLines(ctx context.Context, root string, groups ...[]editedRenameCandidate) (bool, error) {
	batch, err := startRevisionBatch(ctx, root)
	if err != nil {
		return false, err
	}
	defer batch.stop(false)
	totalLines := 0
	for _, candidates := range groups {
		for i := range candidates {
			if err := ctx.Err(); err != nil {
				return false, err
			}
			data, err := batch.read(candidates[i].entry, editedRenameMaxBytes)
			if err != nil {
				return false, fmt.Errorf("reading committed move candidate: %w", err)
			}
			if !utf8.Valid(data) || bytes.IndexByte(data, 0) >= 0 {
				continue
			}
			candidate := &candidates[i]
			lines := map[string]int{}
			text := maskSource(shapeLanguage(candidate.source.file), string(data), true)
			for text != "" {
				line, rest, _ := strings.Cut(text, "\n")
				text = rest
				line = strings.TrimSpace(line)
				if line == "" {
					continue
				}
				lines[line]++
				candidate.codeBytes += len(line)
				if len(lines)+totalLines > editedRenameMaxLines {
					return false, nil
				}
			}
			totalLines += len(lines)
			candidate.lines = lines
		}
	}
	return true, batch.stop(true)
}

// Score exact comment-masked lines, counting duplicates only as often as
// they appear on both sides. A minimum of distinct substantial lines prevents
// repeated braces, headers, or one long shared line from pairing.
func editedRenameScore(a, b editedRenameCandidate) int {
	left, right := a.lines, b.lines
	if len(left) > len(right) {
		left, right = right, left
	}
	shared, substantial, substantialBytes := 0, 0, 0
	for line, count := range left {
		copies := min(count, right[line])
		if copies == 0 {
			continue
		}
		shared += copies * len(line)
		if len(line) >= 8 {
			substantial++
			substantialBytes += len(line)
		}
	}
	if substantial < 4 || substantialBytes < 128 {
		return 0
	}
	return int(int64(shared) * 10000 / int64(max(a.codeBytes, b.codeBytes)))
}

type editedRenameBest struct {
	index, score, runnerUp int
}

func (b *editedRenameBest) consider(index, score int) {
	if score > b.score {
		b.index, b.score, b.runnerUp = index, score, b.score
	} else if score > b.runnerUp {
		b.runnerUp = score
	}
}

// EditedFileRenames uses only the analyzed committed sources that are absent
// from the opposite tree. It keeps exact pairs authoritative and refuses
// ambiguous or incomplete similarity matches.
func (p *RevisionPair) EditedFileRenames(ctx context.Context, base, head RevisionStats, exact []FileRename) (EditedFileRenameReport, error) {
	report := EditedFileRenameReport{Status: "complete", Moves: []EditedFileRename{}, Ambiguities: []EditedFileRenameAmbiguity{}}
	if !hasMissingSource(base, head) || !hasMissingSource(head, base) {
		return report, nil
	}
	from, to := map[string]bool{}, map[string]bool{}
	for _, match := range exact {
		from[match.From], to[match.To] = true, true
	}
	before := editedRemainingSources(p.base, base, head, from)
	after := editedRemainingSources(p.head, head, base, to)
	if len(before) == 0 || len(after) == 0 {
		return report, nil
	}
	var size int64
	for _, candidates := range [][]editedRenameCandidate{before, after} {
		for _, c := range candidates {
			size += c.entry.size
		}
	}
	if len(before)+len(after) > editedRenameMaxFiles || size > editedRenameMaxBytes {
		report.Status = "budget_exceeded"
		return report, nil
	}
	complete, err := readEditedRenameLines(ctx, p.root, before, after)
	if err != nil {
		return report, err
	}
	if !complete {
		report.Status = "budget_exceeded"
		return report, nil
	}
	bestBefore, bestAfter := make([]editedRenameBest, len(before)), make([]editedRenameBest, len(after))
	checks := 0
	for i, a := range before {
		if err := ctx.Err(); err != nil {
			return report, err
		}
		for j, b := range after {
			if a.source.extension != b.source.extension || a.source.hash == b.source.hash ||
				int64(min(a.codeBytes, b.codeBytes))*10000 < editedRenameMinScore*int64(max(a.codeBytes, b.codeBytes)) {
				continue
			}
			checks += min(len(a.lines), len(b.lines))
			if checks > editedRenameMaxChecks {
				report.Status = "budget_exceeded"
				return report, nil
			}
			score := editedRenameScore(a, b)
			bestBefore[i].consider(j, score)
			bestAfter[j].consider(i, score)
		}
	}
	for i, best := range bestBefore {
		if best.score < editedRenameMinScore {
			continue
		}
		a, b := before[i], after[best.index]
		back := bestAfter[best.index]
		score := float64(best.score) / 100
		reason := ""
		switch {
		case a.duplicate || b.duplicate:
			reason = "duplicate_content"
		case back.index != i || best.score-best.runnerUp < editedRenameMinMargin || back.score-back.runnerUp < editedRenameMinMargin:
			reason = "competing_candidates"
		}
		if reason != "" {
			report.Ambiguities = append(report.Ambiguities, EditedFileRenameAmbiguity{From: a.source.file,
				BestTo: b.source.file, SimilarityPercent: score, Reason: reason})
			continue
		}
		report.Moves = append(report.Moves, EditedFileRename{From: a.source.file, To: b.source.file,
			BeforeHash: a.source.hash, AfterHash: b.source.hash, SimilarityPercent: score})
	}
	return report, nil
}
