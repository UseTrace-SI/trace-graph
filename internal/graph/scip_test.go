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
