package graph

import "strings"

// Evidence says what a relationship rests on, so that a reader can tell a
// fact from a guess. It is worked out from what the index already stores.
type Evidence string

// Evidence values, from the strongest to the weakest.
const (
	// EvidenceTyped links were resolved by Go's type checker over the
	// module's own source.
	EvidenceTyped Evidence = "typed"
	// EvidenceSCIP links come from an imported SCIP index, which the
	// language's own compiler or type checker produced.
	EvidenceSCIP Evidence = "scip"
	// EvidenceImport links follow an import statement to one declaration.
	EvidenceImport Evidence = "import"
	// EvidenceLexical links join a name to the only declaration it can mean
	// in its file or package, without type information.
	EvidenceLexical Evidence = "lexical"
	// EvidenceDynamic links are one possibility of several: an implementation
	// an interface call may reach, or a function passed on as a value.
	EvidenceDynamic Evidence = "dynamic"
	// EvidenceNaming means only that two files are named after each other.
	EvidenceNaming Evidence = "naming"
	// EvidenceUnknown is a call whose name fits and whose target is unknown.
	EvidenceUnknown Evidence = "unknown"
)

var evidenceOrder = []Evidence{EvidenceTyped, EvidenceSCIP, EvidenceImport, EvidenceLexical, EvidenceDynamic, EvidenceNaming, EvidenceUnknown}

// rank orders evidence: the higher, the weaker.
func (e Evidence) rank() int {
	for i, known := range evidenceOrder {
		if e == known {
			return i
		}
	}
	return len(evidenceOrder)
}

// weaker returns the weaker of two links: a chain is as good as its worst one.
func weaker(a, b Evidence) Evidence {
	if b.rank() > a.rank() {
		return b
	}
	return a
}

// linkEvidence classifies a stored relationship that has a target.
func linkEvidence(kind, resolution, hint string, sameFile bool) Evidence {
	if kind == "dispatch" || kind == "reference" && hint != goPackageValueHint {
		return EvidenceDynamic
	}
	switch resolution {
	case "typed":
		return EvidenceTyped
	case "scip":
		return EvidenceSCIP
	case "lexical":
		// The lexical analyzers leave a file only through an import.
		if strings.HasPrefix(hint, "package:") || (strings.HasPrefix(hint, "lex") && !sameFile) {
			return EvidenceImport
		}
		return EvidenceLexical
	}
	return EvidenceUnknown
}
