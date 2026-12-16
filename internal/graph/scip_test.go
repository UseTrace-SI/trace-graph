package graph

import (
	"context"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"

	"github.com/UseTrace-SI/trace-graph/internal/store"
)

func encodeTag(fieldNum, wireType uint64) []byte {
	return binary.AppendUvarint(nil, (fieldNum<<3)|wireType)
}

func encodeBytesField(fieldNum uint64, payload []byte) []byte {
	out := encodeTag(fieldNum, 2)
	out = binary.AppendUvarint(out, uint64(len(payload)))
	return append(out, payload...)
}

func encodeVarintField(fieldNum, val uint64) []byte {
	out := encodeTag(fieldNum, 0)
	return binary.AppendUvarint(out, val)
}

func encodeSCIPOccurrence(line int, sym string, roles uint64) []byte {
	var packed []byte
	packed = binary.AppendUvarint(packed, uint64(line)) // 0-based line
	packed = binary.AppendUvarint(packed, 0)
	packed = binary.AppendUvarint(packed, 10)
	var out []byte
	out = append(out, encodeBytesField(1, packed)...)
	out = append(out, encodeBytesField(2, []byte(sym))...)
	if roles != 0 {
		out = append(out, encodeVarintField(3, roles)...)
	}
	return out
}

func encodeSCIPSymbolInfo(sym string, implTarget string) []byte {
	var out []byte
	out = append(out, encodeBytesField(1, []byte(sym))...)
	if implTarget != "" {
		var rel []byte
		rel = append(rel, encodeBytesField(1, []byte(implTarget))...)
		rel = append(rel, encodeVarintField(3, 1)...) // is_implementation = true
		out = append(out, encodeBytesField(4, rel)...)
	}
	return out
}

func TestImportSCIPResolvesSymbolsCallsAndImplements(t *testing.T) {
	repo := t.TempDir()
	db, err := store.Open(filepath.Join(repo, "graph.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	const (
		ifaceSym  = "scip-typescript npm app 1.0.0 src/`auth.ts`/Authenticator#"
		implSym   = "scip-typescript npm app 1.0.0 src/`auth.ts`/TokenAuth#"
		verifySym = "scip-typescript npm app 1.0.0 src/`auth.ts`/TokenAuth#verify()."
		handleSym = "scip-typescript npm app 1.0.0 src/`handler.ts`/handleRequest()."
	)

	var authDoc []byte
	authDoc = append(authDoc, encodeBytesField(1, []byte("src/auth.ts"))...)
	authDoc = append(authDoc, encodeBytesField(2, encodeSCIPOccurrence(0, ifaceSym, scipRoleDef))...)
	authDoc = append(authDoc, encodeBytesField(2, encodeSCIPOccurrence(4, implSym, scipRoleDef))...)
	authDoc = append(authDoc, encodeBytesField(2, encodeSCIPOccurrence(6, verifySym, scipRoleDef))...)
	authDoc = append(authDoc, encodeBytesField(3, encodeSCIPSymbolInfo(implSym, ifaceSym))...)

	var handlerDoc []byte
	handlerDoc = append(handlerDoc, encodeBytesField(1, []byte("src/handler.ts"))...)
	handlerDoc = append(handlerDoc, encodeBytesField(2, encodeSCIPOccurrence(9, handleSym, scipRoleDef))...)
	handlerDoc = append(handlerDoc, encodeBytesField(2, encodeSCIPOccurrence(12, verifySym, 0))...)

	// Secret path must be ignored.
	var secretDoc []byte
	secretDoc = append(secretDoc, encodeBytesField(1, []byte(".env"))...)
	secretDoc = append(secretDoc, encodeBytesField(2, encodeSCIPOccurrence(0, "scip-env . . . SECRET.", scipRoleDef))...)

	var indexBytes []byte
	indexBytes = append(indexBytes, encodeBytesField(2, authDoc)...)
	indexBytes = append(indexBytes, encodeBytesField(2, handlerDoc)...)
	indexBytes = append(indexBytes, encodeBytesField(2, secretDoc)...)

	scipFile := filepath.Join(repo, "index.scip")
	if err := os.WriteFile(scipFile, indexBytes, 0600); err != nil {
		t.Fatal(err)
	}

	report, err := ImportSCIP(context.Background(), repo, scipFile, db)
	if err != nil {
		t.Fatalf("ImportSCIP: %v", err)
	}
	if report.Documents != 2 || report.Symbols != 4 || report.Implements != 1 || report.Relations != 2 {
		t.Fatalf("unexpected SCIP report: %+v", report)
	}

	// Verify resolved call edge from handleRequest -> verify with resolution='scip'.
	var resolution string
	err = db.QueryRow(`SELECT rt.resolution FROM relations r JOIN relation_targets rt ON rt.relation_id=r.id WHERE r.from_symbol='handleRequest' AND r.to_symbol='verify' AND r.kind='call'`).Scan(&resolution)
	if err != nil || resolution != "scip" {
		t.Fatalf("expected scip call edge, got resolution=%q err=%v", resolution, err)
	}

	// Verify implements edge from TokenAuth -> Authenticator.
	err = db.QueryRow(`SELECT rt.resolution FROM relations r JOIN relation_targets rt ON rt.relation_id=r.id WHERE r.from_symbol='TokenAuth' AND r.to_symbol='Authenticator' AND r.kind='implements'`).Scan(&resolution)
	if err != nil || resolution != "scip" {
		t.Fatalf("expected scip implements edge, got resolution=%q err=%v", resolution, err)
	}
}

func TestImportSCIPSecurityAndMalformedInputs(t *testing.T) {
	repo := t.TempDir()
	db, err := store.Open(filepath.Join(repo, "graph.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// 1. Malformed/truncated protobuf must fail cleanly.
	badFile := filepath.Join(repo, "bad.scip")
	if err := os.WriteFile(badFile, []byte{0x12, 0x7f, 0x01, 0x02}, 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := ImportSCIP(context.Background(), repo, badFile, db); err == nil {
		t.Fatal("expected error for truncated SCIP payload")
	}

	// 2. Symlink SCIP file must be refused.
	targetFile := filepath.Join(repo, "real.scip")
	if err := os.WriteFile(targetFile, nil, 0600); err != nil {
		t.Fatal(err)
	}
	linkFile := filepath.Join(repo, "link.scip")
	if err := os.Symlink(targetFile, linkFile); err != nil {
		t.Fatal(err)
	}
	if _, err := ImportSCIP(context.Background(), repo, linkFile, db); err == nil {
		t.Fatal("expected error for symlink SCIP file")
	}

	// 3. Path-traversal and absolute paths inside SCIP documents must be skipped.
	var escapeDoc, absDoc []byte
	escapeDoc = append(escapeDoc, encodeBytesField(1, []byte("../outside.ts"))...)
	escapeDoc = append(escapeDoc, encodeBytesField(2, encodeSCIPOccurrence(0, "scip-ts npm a 1.0 outside/Leak().", scipRoleDef))...)
	absDoc = append(absDoc, encodeBytesField(1, []byte("/etc/passwd"))...)
	absDoc = append(absDoc, encodeBytesField(2, encodeSCIPOccurrence(0, "scip-ts npm a 1.0 etc/Passwd().", scipRoleDef))...)
	var idx []byte
	idx = append(idx, encodeBytesField(2, escapeDoc)...)
	idx = append(idx, encodeBytesField(2, absDoc)...)
	travFile := filepath.Join(repo, "traversal.scip")
	if err := os.WriteFile(travFile, idx, 0600); err != nil {
		t.Fatal(err)
	}
	rep, err := ImportSCIP(context.Background(), repo, travFile, db)
	if err != nil {
		t.Fatalf("unexpected error on traversal SCIP: %v", err)
	}
	if rep.Documents != 0 || rep.Symbols != 0 {
		t.Fatalf("unsafe paths were not skipped: %+v", rep)
	}
}

func TestImportSCIPHonorsTraceignore(t *testing.T) {
	repo, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(repo, ".traceignore"), []byte("ignored/\n"), 0600); err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(repo, "graph.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	var doc []byte
	doc = append(doc, encodeBytesField(1, []byte("ignored/secret.ts"))...)
	doc = append(doc, encodeBytesField(2, encodeSCIPOccurrence(0, "scip-ts npm a 1.0 ignored/Hidden().", scipRoleDef))...)
	scipFile := filepath.Join(repo, "ignored.scip")
	if err := os.WriteFile(scipFile, encodeBytesField(2, doc), 0600); err != nil {
		t.Fatal(err)
	}
	rep, err := ImportSCIP(context.Background(), repo, scipFile, db)
	if err != nil {
		t.Fatal(err)
	}
	if rep.Documents != 0 || rep.Symbols != 0 {
		t.Fatalf(".traceignore did not exclude SCIP document: %+v", rep)
	}
}

func TestImportSCIPFuncKindAndAtomicReimportReplacesStaleData(t *testing.T) {
	repo1, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	repo2, err := filepath.EvalSymlinks(t.TempDir())
	if err != nil {
		t.Fatal(err)
	}
	db, err := store.Open(filepath.Join(t.TempDir(), "graph.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	// Populate a second repo in the same DB to ensure re-import only clears repo1.
	if err := os.WriteFile(filepath.Join(repo2, "keep.go"), []byte("package p\nfunc KeepOtherRepo() {}\n"), 0600); err != nil {
		t.Fatal(err)
	}
	if _, err := AnalyzeRepo(repo2, db); err != nil {
		t.Fatal(err)
	}

	const (
		typeSym   = "scip-go gomod app v0 pkg/Auth#"
		methodSym = "scip-go gomod app v0 pkg/Auth#Verify()."
		topFnSym  = "scip-go gomod app v0 pkg/Handle()."
		staleSym  = "scip-go gomod app v0 pkg/OldFunc()."
		newFnSym  = "scip-go gomod app v0 pkg/NewFunc()."
	)
	buildSCIP := func(path string, docs ...[]byte) string {
		var buf []byte
		for _, d := range docs {
			buf = append(buf, encodeBytesField(2, d)...)
		}
		if err := os.WriteFile(path, buf, 0600); err != nil {
			t.Fatal(err)
		}
		return path
	}

	var docV1 []byte
	docV1 = append(docV1, encodeBytesField(1, []byte("pkg/auth.go"))...)
	docV1 = append(docV1, encodeBytesField(2, encodeSCIPOccurrence(1, typeSym, scipRoleDef))...)
	docV1 = append(docV1, encodeBytesField(2, encodeSCIPOccurrence(3, methodSym, scipRoleDef))...)
	docV1 = append(docV1, encodeBytesField(2, encodeSCIPOccurrence(6, topFnSym, scipRoleDef))...)
	docV1 = append(docV1, encodeBytesField(2, encodeSCIPOccurrence(10, staleSym, scipRoleDef))...)
	docV1 = append(docV1, encodeBytesField(2, encodeSCIPOccurrence(12, methodSym, 0))...)

	scipV1 := buildSCIP(filepath.Join(repo1, "v1.scip"), docV1)
	if _, err := ImportSCIP(context.Background(), repo1, scipV1, db); err != nil {
		t.Fatalf("ImportSCIP v1: %v", err)
	}

	for name, wantKind := range map[string]string{"Handle": "func", "OldFunc": "func", "Verify": "method", "Auth": "type"} {
		var got string
		if err := db.QueryRow("SELECT kind FROM symbols WHERE repo=? AND name=?", repo1, name).Scan(&got); err != nil || got != wantKind {
			t.Fatalf("%s: kind=%q want %q (err=%v)", name, got, wantKind, err)
		}
	}

	// Re-import v2 without OldFunc and with NewFunc.
	var docV2 []byte
	docV2 = append(docV2, encodeBytesField(1, []byte("pkg/auth.go"))...)
	docV2 = append(docV2, encodeBytesField(2, encodeSCIPOccurrence(1, newFnSym, scipRoleDef))...)

	scipV2 := buildSCIP(filepath.Join(repo1, "v2.scip"), docV2)
	rep, err := ImportSCIP(context.Background(), repo1, scipV2, db)
	if err != nil {
		t.Fatalf("ImportSCIP v2: %v", err)
	}
	if rep.Symbols != 1 || rep.Relations != 0 {
		t.Fatalf("unexpected v2 report: %+v", rep)
	}

	var n int
	if err := db.QueryRow("SELECT count(*) FROM symbols WHERE repo=? AND name='OldFunc'", repo1).Scan(&n); err != nil || n != 0 {
		t.Fatalf("stale symbol survived re-import: %d %v", n, err)
	}
	if err := db.QueryRow("SELECT count(*) FROM relations WHERE repo=?", repo1).Scan(&n); err != nil || n != 0 {
		t.Fatalf("stale relations survived re-import: %d %v", n, err)
	}
	if err := db.QueryRow("SELECT count(*) FROM symbols WHERE repo=? AND name='NewFunc' AND kind='func'", repo1).Scan(&n); err != nil || n != 1 {
		t.Fatalf("new symbol missing after re-import: %d %v", n, err)
	}
	if err := db.QueryRow("SELECT count(*) FROM symbols WHERE repo=? AND name='KeepOtherRepo'", repo2).Scan(&n); err != nil || n != 1 {
		t.Fatalf("re-import damaged another repository: %d %v", n, err)
	}
}

func TestSCIPDecoderCapsMaliciousInputs(t *testing.T) {
	// Zero-filled garbage must be rejected (field number 0 is invalid protobuf).
	if _, err := parseSCIPIndex([]byte{0, 0, 0, 0}); err == nil {
		t.Fatal("expected error for zero-filled protobuf payload")
	}

	// Excess occurrences cap.
	var doc []byte
	doc = append(doc, encodeBytesField(1, []byte("a.go"))...)
	for i := 0; i < 5; i++ {
		doc = append(doc, encodeBytesField(2, encodeSCIPOccurrence(i, "scip-go gomod a v0 a/F().", scipRoleDef))...)
	}
	idx := encodeBytesField(2, doc)
	dec := &scipDecoder{maxDocs: 10, maxOccurrences: 3, maxSymbolInfos: 10, maxRelationships: 10, maxFields: 1000, maxRangeElems: 16}
	if _, err := dec.parseIndex(idx); err == nil {
		t.Fatal("expected error when occurrence cap exceeded")
	}

	// Excess packed range varints cap.
	var packed []byte
	for i := 0; i < 10; i++ {
		packed = binary.AppendUvarint(packed, uint64(i))
	}
	occ := encodeBytesField(1, packed)
	var rangeDoc []byte
	rangeDoc = append(rangeDoc, encodeBytesField(1, []byte("a.go"))...)
	rangeDoc = append(rangeDoc, encodeBytesField(2, occ)...)
	decRange := &scipDecoder{maxDocs: 10, maxOccurrences: 10, maxSymbolInfos: 10, maxRelationships: 10, maxFields: 1000, maxRangeElems: 4}
	if _, err := decRange.parseIndex(encodeBytesField(2, rangeDoc)); err == nil {
		t.Fatal("expected error when range element cap exceeded")
	}

	// Excess total protobuf fields cap.
	decFields := &scipDecoder{maxDocs: 10, maxOccurrences: 10, maxSymbolInfos: 10, maxRelationships: 10, maxFields: 3, maxRangeElems: 16}
	if _, err := decFields.parseIndex(idx); err == nil {
		t.Fatal("expected error when total field cap exceeded")
	}
}

func TestImportSCIPGuardsDanglingRelationsAndWindowsDrivePaths(t *testing.T) {
	for _, bad := range []string{`C:\Windows\System32\evil.ts`, `C:/src/app.ts`, `c:relative.ts`, `/abs/path.ts`, `../escape.ts`} {
		if got, ok := cleanSCIPPath(bad, nil); ok {
			t.Fatalf("cleanSCIPPath(%q) accepted as %q", bad, got)
		}
	}
	if got, ok := cleanSCIPPath(`src\app.ts`, nil); !ok || got != "src/app.ts" {
		t.Fatalf("cleanSCIPPath valid relative path: got %q, %v", got, ok)
	}

	orig := maxSCIPRecords
	maxSCIPRecords = 2
	t.Cleanup(func() { maxSCIPRecords = orig })

	repo := t.TempDir()
	db, err := store.Open(filepath.Join(repo, "graph.db"))
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()

	const (
		symA = "scip-go gomod app v0 pkg/A()."
		symB = "scip-go gomod app v0 pkg/B()."
		symC = "scip-go gomod app v0 pkg/C()." // dropped by maxSCIPRecords=2
	)
	var doc []byte
	doc = append(doc, encodeBytesField(1, []byte("pkg/p.go"))...)
	doc = append(doc, encodeBytesField(2, encodeSCIPOccurrence(1, symA, scipRoleDef))...)
	doc = append(doc, encodeBytesField(2, encodeSCIPOccurrence(2, symB, 0))...)
	doc = append(doc, encodeBytesField(2, encodeSCIPOccurrence(3, symC, 0))...) // targets truncated symC
	doc = append(doc, encodeBytesField(2, encodeSCIPOccurrence(5, symB, scipRoleDef))...)
	doc = append(doc, encodeBytesField(2, encodeSCIPOccurrence(10, symC, scipRoleDef))...)
	doc = append(doc, encodeBytesField(2, encodeSCIPOccurrence(11, symA, 0))...) // caller is truncated symC

	scipFile := filepath.Join(repo, "capped.scip")
	if err := os.WriteFile(scipFile, encodeBytesField(2, doc), 0600); err != nil {
		t.Fatal(err)
	}
	rep, err := ImportSCIP(context.Background(), repo, scipFile, db)
	if err != nil {
		t.Fatalf("ImportSCIP: %v", err)
	}
	if !rep.Truncated || rep.Symbols != 2 || rep.Relations != 1 {
		t.Fatalf("unexpected capped SCIP report: %+v", rep)
	}
	var dangling int
	err = db.QueryRow(`SELECT count(*) FROM relation_targets t
		WHERE t.from_id NOT IN (SELECT id FROM symbols)
		   OR (t.to_id IS NOT NULL AND t.to_id NOT IN (SELECT id FROM symbols))`).Scan(&dangling)
	if err != nil || dangling != 0 {
		t.Fatalf("dangling relation_targets after truncation: %d (err=%v)", dangling, err)
	}
}
