package graph

import (
	"context"
	"database/sql"
	"encoding/binary"
	"fmt"
	"io"
	"os"
	pathpkg "path"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/UseTrace-SI/trace-graph/internal/embed"
	"github.com/UseTrace-SI/trace-graph/internal/ident"
)

const (
	maxSCIPBytes         = 64 << 20 // 64 MiB
	maxSCIPDocuments     = 100000
	maxSCIPOccurrences   = 2000000
	maxSCIPSymbolInfos   = 1000000
	maxSCIPRelationships = 1000000
	maxSCIPFields        = 10000000
	maxSCIPRangeElems    = 64
	scipRoleDef          = 1
)

// maxSCIPRecords bounds imported symbols and relations each; tests lower it.
var maxSCIPRecords = 500000

// SCIPReport summarizes an imported SCIP index.
type SCIPReport struct {
	Documents  int  `json:"documents"`
	Symbols    int  `json:"symbols"`
	Relations  int  `json:"relations"`
	Implements int  `json:"implements"`
	Truncated  bool `json:"truncated,omitempty"`
}

type scipDoc struct {
	path        string
	occurrences []scipOccurrence
	symbols     []scipSymbolInfo
}

type scipOccurrence struct {
	line   int
	symbol string
	roles  int32
}

type scipSymbolInfo struct {
	symbol        string
	relationships []scipRelationship
}

type scipRelationship struct {
	symbol           string
	isReference      bool
	isImplementation bool
}

// ImportSCIP decodes a binary SCIP (Source Code Intelligence Protocol) index
// file and upserts its compiler-resolved symbols, call/reference edges and
// interface implementation edges into db for repo.
func ImportSCIP(ctx context.Context, repo, scipPath string, db *sql.DB) (SCIPReport, error) {
	ctx, cancel := context.WithTimeout(ctx, 2*time.Minute)
	defer cancel()
	root, err := canonicalRoot(repo)
	if err != nil {
		return SCIPReport{}, err
	}
	ignored, err := projectExclusions(root)
	if err != nil {
		return SCIPReport{}, err
	}
	rootAnchor, err := os.OpenRoot(filepath.Dir(scipPath))
	if err != nil {
		return SCIPReport{}, fmt.Errorf("opening SCIP directory: %w", err)
	}
	defer rootAnchor.Close()
	scipBase := filepath.Base(scipPath)
	info, err := rootAnchor.Lstat(scipBase)
	if err != nil {
		return SCIPReport{}, fmt.Errorf("stat SCIP index: %w", err)
	}
	if !info.Mode().IsRegular() {
		return SCIPReport{}, fmt.Errorf("SCIP index must be a regular file: %s", scipPath)
	}
	if info.Size() > maxSCIPBytes {
		return SCIPReport{}, fmt.Errorf("SCIP index exceeds 64 MiB limit")
	}
	f, err := rootAnchor.OpenFile(scipBase, openReadOnlyFlags, 0)
	if err != nil {
		return SCIPReport{}, fmt.Errorf("opening SCIP index: %w", err)
	}
	openedInfo, err := f.Stat()
	if err != nil || !os.SameFile(info, openedInfo) {
		f.Close()
		return SCIPReport{}, fmt.Errorf("SCIP index changed while opening")
	}
	data, err := io.ReadAll(io.LimitReader(f, maxSCIPBytes+1))
	f.Close()
	if err != nil {
		return SCIPReport{}, fmt.Errorf("reading SCIP index: %w", err)
	}
	if len(data) > maxSCIPBytes {
		return SCIPReport{}, fmt.Errorf("SCIP index exceeds 64 MiB limit")
	}
	docs, err := parseSCIPIndex(data)
	if err != nil {
		return SCIPReport{}, fmt.Errorf("parsing SCIP index: %w", err)
	}

	type defEntry struct {
		id, file, name, kind, scipSym string
		line                          int
	}
	defsBySCIP := map[string]defEntry{}
	defsByFile := map[string][]defEntry{}
	validDocs := make([]scipDoc, 0, len(docs))

	for _, d := range docs {
		rel, ok := cleanSCIPPath(d.path, ignored)
		if !ok {
			continue
		}
		d.path = rel
		validDocs = append(validDocs, d)
		for _, occ := range d.occurrences {
			if occ.roles&scipRoleDef == 0 || occ.symbol == "" || strings.HasPrefix(occ.symbol, "local ") {
				continue
			}
			name, kind := parseSCIPSymbolDescriptor(occ.symbol)
			if name == "" {
				continue
			}
			line := occ.line
			if line < 1 {
				line = 1
			}
			id := scopedID(root, goSymbolID(rel, name, line))
			entry := defEntry{id: id, file: rel, name: name, kind: kind, scipSym: occ.symbol, line: line}
			if _, exists := defsBySCIP[occ.symbol]; !exists {
				defsBySCIP[occ.symbol] = entry
			}
			defsByFile[rel] = append(defsByFile[rel], entry)
		}
	}
	for rel := range defsByFile {
		sort.Slice(defsByFile[rel], func(i, j int) bool { return defsByFile[rel][i].line < defsByFile[rel][j].line })
	}

	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		if isIndexBusy(err) {
			return SCIPReport{}, indexBusyError(err)
		}
		return SCIPReport{}, err
	}
	defer tx.Rollback()

	// Clear prior repository rows atomically inside this transaction so a
	// re-import replaces stale symbols, relations, and cache metadata cleanly
	// without affecting other repositories sharing the same database.
	for _, table := range []string{"relations", "symbols", "file_cache_v2", "file_warnings", "repo_resolution"} {
		if _, err := tx.ExecContext(ctx, "DELETE FROM "+table+" WHERE repo=?", root); err != nil {
			return SCIPReport{}, err
		}
	}

	symStmt, err := tx.PrepareContext(ctx, `INSERT INTO symbols(id,repo,file,name,kind,line,signature,terms) VALUES(?,?,?,?,?,?,?,?)
		ON CONFLICT(id) DO UPDATE SET repo=excluded.repo,file=excluded.file,name=excluded.name,kind=excluded.kind,line=excluded.line,signature=excluded.signature,terms=excluded.terms`)
	if err != nil {
		return SCIPReport{}, err
	}
	defer symStmt.Close()
	scopeStmt, err := tx.PrepareContext(ctx, `INSERT INTO symbol_scopes(symbol_id,repo,namespace) VALUES(?,?,?)
		ON CONFLICT(symbol_id) DO UPDATE SET repo=excluded.repo,namespace=excluded.namespace`)
	if err != nil {
		return SCIPReport{}, err
	}
	defer scopeStmt.Close()
	embStmt, err := tx.PrepareContext(ctx, "INSERT OR REPLACE INTO symbol_embeddings(symbol_id,dim,vector) VALUES(?,?,?)")
	if err != nil {
		return SCIPReport{}, err
	}
	defer embStmt.Close()
	relStmt, err := tx.PrepareContext(ctx, "INSERT OR REPLACE INTO relations(id,repo,from_symbol,to_symbol,kind,file,line) VALUES(?,?,?,?,?,?,?)")
	if err != nil {
		return SCIPReport{}, err
	}
	defer relStmt.Close()
	tgtStmt, err := tx.PrepareContext(ctx, "INSERT OR REPLACE INTO relation_targets(relation_id,from_id,to_id,namespace,hint,resolution) VALUES(?,?,?,?,?,?)")
	if err != nil {
		return SCIPReport{}, err
	}
	defer tgtStmt.Close()

	var report SCIPReport
	report.Documents = len(validDocs)
	scipKeys := make([]string, 0, len(defsBySCIP))
	for k := range defsBySCIP {
		scipKeys = append(scipKeys, k)
	}
	sort.Strings(scipKeys)
	writtenSyms := map[string]bool{}
	for _, k := range scipKeys {
		entry := defsBySCIP[k]
		if writtenSyms[entry.id] {
			continue
		}
		if report.Symbols >= maxSCIPRecords {
			report.Truncated = true
			break
		}
		writtenSyms[entry.id] = true
		if _, err := symStmt.ExecContext(ctx, entry.id, root, entry.file, entry.name, entry.kind, entry.line, entry.scipSym, ident.Terms(entry.name)); err != nil {
			return SCIPReport{}, err
		}
		if _, err := scopeStmt.ExecContext(ctx, entry.id, root, pathpkg.Dir(entry.file)); err != nil {
			return SCIPReport{}, err
		}
		vec := embed.Encode(embed.Embed(embed.SymbolText(entry.file, entry.name, entry.scipSym)))
		if _, err := embStmt.ExecContext(ctx, entry.id, embed.Dim, vec); err != nil {
			return SCIPReport{}, err
		}
		report.Symbols++
	}

	writtenRels := map[string]bool{}
	addRel := func(fromID, fromName, toID, toName, kind, file string, line int) error {
		if fromID == "" || toID == "" || fromID == toID {
			return nil
		}
		if !writtenSyms[fromID] || !writtenSyms[toID] {
			report.Truncated = true
			return nil
		}
		if line < 1 {
			line = 1
		}
		rid := scopedID(root, "scip:"+file+":"+strconv.Itoa(line)+":"+kind+":"+fromName+"->"+toName)
		if writtenRels[rid] {
			return nil
		}
		if len(writtenRels) >= maxSCIPRecords {
			report.Truncated = true
			return nil
		}
		writtenRels[rid] = true
		if _, err := relStmt.ExecContext(ctx, rid, root, fromName, toName, kind, file, line); err != nil {
			return err
		}
		if _, err := tgtStmt.ExecContext(ctx, rid, fromID, toID, "", toName, "scip"); err != nil {
			return err
		}
		report.Relations++
		if kind == "implements" {
			report.Implements++
		}
		return nil
	}

	for _, d := range validDocs {
		fileDefs := defsByFile[d.path]
		for _, symInfo := range d.symbols {
			fromDef, ok := defsBySCIP[symInfo.symbol]
			if !ok {
				continue
			}
			for _, rel := range symInfo.relationships {
				if !rel.isImplementation {
					continue
				}
				toDef, ok := defsBySCIP[rel.symbol]
				if !ok {
					continue
				}
				if err := addRel(fromDef.id, fromDef.name, toDef.id, toDef.name, "implements", fromDef.file, fromDef.line); err != nil {
					return SCIPReport{}, err
				}
			}
		}
		for _, occ := range d.occurrences {
			if occ.roles&scipRoleDef != 0 || occ.symbol == "" || strings.HasPrefix(occ.symbol, "local ") {
				continue
			}
			target, ok := defsBySCIP[occ.symbol]
			if !ok {
				continue
			}
			// Attribute the reference to the nearest preceding definition in
			// the same file (enclosing function/method/type).
			line := occ.line
			if line < 1 {
				line = 1
			}
			var caller defEntry
			found := false
			for _, def := range fileDefs {
				if def.line <= line {
					caller = def
					found = true
				} else {
					break
				}
			}
			if !found {
				continue
			}
			if err := addRel(caller.id, caller.name, target.id, target.name, "call", d.path, line); err != nil {
				return SCIPReport{}, err
			}
		}
	}

	if _, err := tx.ExecContext(ctx, "INSERT INTO repo_state(repo,indexed_at) VALUES(?,?) ON CONFLICT(repo) DO UPDATE SET indexed_at=excluded.indexed_at", root, time.Now().UnixMilli()); err != nil {
		return SCIPReport{}, err
	}
	if err := tx.Commit(); err != nil {
		if isIndexBusy(err) {
			return SCIPReport{}, indexBusyError(err)
		}
		return SCIPReport{}, err
	}
	return report, nil
}

func hasWindowsVolume(raw string) bool {
	if filepath.VolumeName(raw) != "" {
		return true
	}
	return len(raw) >= 2 && ((raw[0] >= 'a' && raw[0] <= 'z') || (raw[0] >= 'A' && raw[0] <= 'Z')) && raw[1] == ':'
}

func cleanSCIPPath(raw string, ignored func(string) bool) (string, bool) {
	if raw == "" || strings.ContainsRune(raw, 0) || hasWindowsVolume(raw) {
		return "", false
	}
	clean := pathpkg.Clean(strings.ReplaceAll(raw, "\\", "/"))
	if clean == "." || clean == ".." || strings.HasPrefix(clean, "/") || strings.HasPrefix(clean, "../") {
		return "", false
	}
	if excludedSource(clean) || (ignored != nil && ignored(clean)) {
		return "", false
	}
	return clean, true
}

// parseSCIPSymbolDescriptor extracts a human-readable symbol name and kind
// from a SCIP symbol string (e.g. "scip-go gomod pkg v0 pkg/Auth#Verify().").
func parseSCIPSymbolDescriptor(sym string) (name, kind string) {
	// Skip the 4 space-separated package header fields when present.
	parts := strings.SplitN(sym, " ", 5)
	desc := sym
	if len(parts) == 5 {
		desc = parts[4]
	}
	desc = strings.TrimSpace(desc)
	if desc == "" {
		return "", ""
	}
	kind = "symbol"
	switch {
	case strings.HasSuffix(desc, "()."):
		kind = "func"
		desc = strings.TrimSuffix(desc, "().")
	case strings.HasSuffix(desc, "#"):
		kind = "type"
		desc = strings.TrimSuffix(desc, "#")
	case strings.HasSuffix(desc, "."):
		kind = "var"
		desc = strings.TrimSuffix(desc, ".")
	case strings.HasSuffix(desc, "/"):
		kind = "module"
		desc = strings.TrimSuffix(desc, "/")
	}
	// Take the last descriptor segment after '/', '#', or '.'.
	if idx := strings.LastIndexAny(desc, "/#."); idx >= 0 {
		if idx < len(desc)-1 {
			if desc[idx] == '#' && kind == "func" {
				kind = "method"
			}
			desc = desc[idx+1:]
		}
	}
	desc = strings.Trim(desc, "`")
	if desc == "" {
		return "", ""
	}
	return desc, kind
}

// --- Minimal pure-Go protobuf wire decoder for scip.proto ---

type scipDecoder struct {
	maxDocs          int
	maxOccurrences   int
	maxSymbolInfos   int
	maxRelationships int
	maxFields        int
	maxRangeElems    int

	docs          int
	occurrences   int
	symbolInfos   int
	relationships int
	fields        int
}

func defaultSCIPDecoder() *scipDecoder {
	return &scipDecoder{
		maxDocs:          maxSCIPDocuments,
		maxOccurrences:   maxSCIPOccurrences,
		maxSymbolInfos:   maxSCIPSymbolInfos,
		maxRelationships: maxSCIPRelationships,
		maxFields:        maxSCIPFields,
		maxRangeElems:    maxSCIPRangeElems,
	}
}

func (d *scipDecoder) nextTag(b []byte) (fieldNum, wireType uint64, n int, err error) {
	d.fields++
	if d.fields > d.maxFields {
		return 0, 0, 0, fmt.Errorf("SCIP index exceeds %d protobuf fields", d.maxFields)
	}
	fieldNum, wireType, n, err = consumeTag(b)
	if err != nil {
		return 0, 0, 0, err
	}
	if fieldNum == 0 {
		return 0, 0, 0, fmt.Errorf("invalid protobuf field number 0")
	}
	return fieldNum, wireType, n, nil
}

func parseSCIPIndex(b []byte) ([]scipDoc, error) {
	return defaultSCIPDecoder().parseIndex(b)
}

func (d *scipDecoder) parseIndex(b []byte) ([]scipDoc, error) {
	var docs []scipDoc
	for len(b) > 0 {
		fieldNum, wireType, n, err := d.nextTag(b)
		if err != nil {
			return nil, err
		}
		b = b[n:]
		if fieldNum == 2 && wireType == 2 { // repeated Document documents = 2
			msg, rest, err := consumeBytes(b)
			if err != nil {
				return nil, err
			}
			b = rest
			d.docs++
			if d.docs > d.maxDocs {
				return nil, fmt.Errorf("SCIP index exceeds %d documents", d.maxDocs)
			}
			doc, err := d.parseDocument(msg)
			if err != nil {
				return nil, err
			}
			docs = append(docs, doc)
			continue
		}
		b, err = skipWireField(b, wireType)
		if err != nil {
			return nil, err
		}
	}
	return docs, nil
}

func (d *scipDecoder) parseDocument(b []byte) (scipDoc, error) {
	var doc scipDoc
	for len(b) > 0 {
		fieldNum, wireType, n, err := d.nextTag(b)
		if err != nil {
			return doc, err
		}
		b = b[n:]
		switch {
		case fieldNum == 1 && wireType == 2: // string relative_path = 1
			val, rest, err := consumeBytes(b)
			if err != nil {
				return doc, err
			}
			doc.path, b = string(val), rest
		case fieldNum == 2 && wireType == 2: // repeated Occurrence occurrences = 2
			msg, rest, err := consumeBytes(b)
			if err != nil {
				return doc, err
			}
			b = rest
			d.occurrences++
			if d.occurrences > d.maxOccurrences {
				return doc, fmt.Errorf("SCIP index exceeds %d occurrences", d.maxOccurrences)
			}
			occ, err := d.parseOccurrence(msg)
			if err != nil {
				return doc, err
			}
			doc.occurrences = append(doc.occurrences, occ)
		case fieldNum == 3 && wireType == 2: // repeated SymbolInformation symbols = 3
			msg, rest, err := consumeBytes(b)
			if err != nil {
				return doc, err
			}
			b = rest
			d.symbolInfos++
			if d.symbolInfos > d.maxSymbolInfos {
				return doc, fmt.Errorf("SCIP index exceeds %d symbol records", d.maxSymbolInfos)
			}
			sym, err := d.parseSymbolInfo(msg)
			if err != nil {
				return doc, err
			}
			doc.symbols = append(doc.symbols, sym)
		default:
			b, err = skipWireField(b, wireType)
			if err != nil {
				return doc, err
			}
		}
	}
	return doc, nil
}

func (d *scipDecoder) parseOccurrence(b []byte) (scipOccurrence, error) {
	var occ scipOccurrence
	haveLine := false
	rangeElems := 0
	for len(b) > 0 {
		fieldNum, wireType, n, err := d.nextTag(b)
		if err != nil {
			return occ, err
		}
		b = b[n:]
		switch {
		case fieldNum == 1 && wireType == 2: // packed repeated int32 range = 1
			packed, rest, err := consumeBytes(b)
			if err != nil {
				return occ, err
			}
			b = rest
			for len(packed) > 0 {
				rangeElems++
				if rangeElems > d.maxRangeElems {
					return occ, fmt.Errorf("SCIP occurrence range exceeds %d elements", d.maxRangeElems)
				}
				v, m, err := consumeVarint(packed)
				if err != nil {
					return occ, err
				}
				packed = packed[m:]
				if !haveLine {
					occ.line = int(int32(v)) + 1
					haveLine = true
				}
			}
		case fieldNum == 1 && wireType == 0: // unpacked int32 range = 1
			rangeElems++
			if rangeElems > d.maxRangeElems {
				return occ, fmt.Errorf("SCIP occurrence range exceeds %d elements", d.maxRangeElems)
			}
			v, m, err := consumeVarint(b)
			if err != nil {
				return occ, err
			}
			b = b[m:]
			if !haveLine {
				occ.line = int(int32(v)) + 1
				haveLine = true
			}
		case fieldNum == 2 && wireType == 2: // string symbol = 2
			val, rest, err := consumeBytes(b)
			if err != nil {
				return occ, err
			}
			occ.symbol, b = string(val), rest
		case fieldNum == 3 && wireType == 0: // int32 symbol_roles = 3
			v, m, err := consumeVarint(b)
			if err != nil {
				return occ, err
			}
			occ.roles, b = int32(v), b[m:]
		default:
			b, err = skipWireField(b, wireType)
			if err != nil {
				return occ, err
			}
		}
	}
	return occ, nil
}

func (d *scipDecoder) parseSymbolInfo(b []byte) (scipSymbolInfo, error) {
	var sym scipSymbolInfo
	for len(b) > 0 {
		fieldNum, wireType, n, err := d.nextTag(b)
		if err != nil {
			return sym, err
		}
		b = b[n:]
		switch {
		case fieldNum == 1 && wireType == 2: // string symbol = 1
			val, rest, err := consumeBytes(b)
			if err != nil {
				return sym, err
			}
			sym.symbol, b = string(val), rest
		case fieldNum == 4 && wireType == 2: // repeated Relationship relationships = 4
			msg, rest, err := consumeBytes(b)
			if err != nil {
				return sym, err
			}
			b = rest
			d.relationships++
			if d.relationships > d.maxRelationships {
				return sym, fmt.Errorf("SCIP index exceeds %d relationships", d.maxRelationships)
			}
			rel, err := d.parseRelationship(msg)
			if err != nil {
				return sym, err
			}
			sym.relationships = append(sym.relationships, rel)
		default:
			b, err = skipWireField(b, wireType)
			if err != nil {
				return sym, err
			}
		}
	}
	return sym, nil
}

func (d *scipDecoder) parseRelationship(b []byte) (scipRelationship, error) {
	var rel scipRelationship
	for len(b) > 0 {
		fieldNum, wireType, n, err := d.nextTag(b)
		if err != nil {
			return rel, err
		}
		b = b[n:]
		switch {
		case fieldNum == 1 && wireType == 2: // string symbol = 1
			val, rest, err := consumeBytes(b)
			if err != nil {
				return rel, err
			}
			rel.symbol, b = string(val), rest
		case fieldNum == 2 && wireType == 0: // bool is_reference = 2
			v, m, err := consumeVarint(b)
			if err != nil {
				return rel, err
			}
			rel.isReference, b = v != 0, b[m:]
		case fieldNum == 3 && wireType == 0: // bool is_implementation = 3
			v, m, err := consumeVarint(b)
			if err != nil {
				return rel, err
			}
			rel.isImplementation, b = v != 0, b[m:]
		default:
			b, err = skipWireField(b, wireType)
			if err != nil {
				return rel, err
			}
		}
	}
	return rel, nil
}

func consumeTag(b []byte) (fieldNum uint64, wireType uint64, n int, err error) {
	tag, n, err := consumeVarint(b)
	if err != nil {
		return 0, 0, 0, err
	}
	return tag >> 3, tag & 7, n, nil
}

func consumeVarint(b []byte) (uint64, int, error) {
	v, n := binary.Uvarint(b)
	if n <= 0 {
		return 0, 0, fmt.Errorf("invalid protobuf varint")
	}
	return v, n, nil
}

func consumeBytes(b []byte) ([]byte, []byte, error) {
	length, n, err := consumeVarint(b)
	if err != nil {
		return nil, nil, err
	}
	b = b[n:]
	if length > uint64(len(b)) {
		return nil, nil, fmt.Errorf("truncated protobuf length-delimited field")
	}
	return b[:length], b[length:], nil
}

func skipWireField(b []byte, wireType uint64) ([]byte, error) {
	switch wireType {
	case 0: // varint
		_, n, err := consumeVarint(b)
		if err != nil {
			return nil, err
		}
		return b[n:], nil
	case 1: // 64-bit
		if len(b) < 8 {
			return nil, fmt.Errorf("truncated 64-bit protobuf field")
		}
		return b[8:], nil
	case 2: // length-delimited
		_, rest, err := consumeBytes(b)
		return rest, err
	case 5: // 32-bit
		if len(b) < 4 {
			return nil, fmt.Errorf("truncated 32-bit protobuf field")
		}
		return b[4:], nil
	default:
		return nil, fmt.Errorf("unsupported protobuf wire type %d", wireType)
	}
}
