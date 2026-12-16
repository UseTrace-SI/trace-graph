package store

import (
	"database/sql"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
)

func TestRegressionConcurrentOpenAndWrite(t *testing.T) {
	path := filepath.Join(t.TempDir(), "graph.db")
	start := make(chan struct{})
	errors := make(chan error, 8)
	var workers sync.WaitGroup
	for i := 0; i < cap(errors); i++ {
		workers.Add(1)
		go func(i int) {
			defer workers.Done()
			<-start
			db, err := Open(path)
			if err != nil {
				errors <- err
				return
			}
			defer db.Close()
			tx, err := db.Begin()
			if err != nil {
				errors <- err
				return
			}
			defer tx.Rollback()
			var count int
			if err = tx.QueryRow("SELECT count(*) FROM symbols").Scan(&count); err == nil {
				_, err = tx.Exec("INSERT INTO symbols(id,repo,file,name,kind,line,signature) VALUES(?, 'repo', 'main.go', 'Symbol', 'func', 1, '')", fmt.Sprintf("symbol-%d", i))
			}
			if err == nil {
				err = tx.Commit()
			}
			errors <- err
		}(i)
	}
	close(start)
	workers.Wait()
	close(errors)
	for err := range errors {
		if err != nil {
			t.Error(err)
		}
	}
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var count int
	if err := db.QueryRow("SELECT count(*) FROM symbols").Scan(&count); err != nil || count != 8 {
		t.Fatalf("concurrent symbols lost: count=%d err=%v", count, err)
	}
}

func TestRegressionLegacyIndexUpgrade(t *testing.T) {
	path := filepath.Join(t.TempDir(), "g.db")
	legacy, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	_, err = legacy.Exec(`CREATE TABLE symbols(id TEXT PRIMARY KEY,repo TEXT NOT NULL,file TEXT NOT NULL,name TEXT NOT NULL,kind TEXT NOT NULL,line INTEGER NOT NULL,signature TEXT);
CREATE VIRTUAL TABLE symbol_fts USING fts5(name,signature,content='symbols',content_rowid='rowid');
INSERT INTO symbol_fts(rowid,name,signature) VALUES(100,'stale','stale');
INSERT INTO symbols VALUES('legacy','.','gone.go','Old','func',1,'func Old');`)
	if err != nil {
		t.Fatal(err)
	}
	legacy.Close()
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	var n int
	if err := db.QueryRow("SELECT count(*) FROM symbols").Scan(&n); err != nil || n != 0 {
		t.Fatalf("unsafe old index retained: %d %v", n, err)
	}
	if _, err := db.Exec("INSERT INTO symbols(id,repo,file,name,kind,line,signature) VALUES('new','repo','new.go','New','func',1,'func New')"); err != nil {
		t.Fatal(err)
	}
	db.Close()
	db, err = Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if err := db.QueryRow("SELECT count(*) FROM symbol_fts WHERE symbol_fts MATCH 'New'").Scan(&n); err != nil || n != 1 {
		t.Fatalf("reopening cleared the rebuilt index: %d %v", n, err)
	}
	if err := db.QueryRow("SELECT count(*) FROM symbol_fts WHERE symbol_fts MATCH 'stale'").Scan(&n); err != nil || n != 0 {
		t.Fatalf("legacy FTS corruption survived: %d %v", n, err)
	}
}

// Reindexing deletes each changed file's relations. Without a (repo, file)
// index that delete visited every relation of the repository, so a cold
// index grew with files x relations and a large module could not finish
// within the one-minute index deadline.
func TestRegressionPerFileRelationDeleteUsesIndex(t *testing.T) {
	db, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	rows, err := db.Query("EXPLAIN QUERY PLAN DELETE FROM relations WHERE repo=? AND file=?", "repo", "file.go")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var plan []string
	for rows.Next() {
		var id, parent, unused int
		var detail string
		if err := rows.Scan(&id, &parent, &unused, &detail); err != nil {
			t.Fatal(err)
		}
		plan = append(plan, detail)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	// The second row is the foreign-key cascade into relation_targets.
	if len(plan) == 0 || !strings.HasPrefix(plan[0], "SEARCH relations ") || !strings.Contains(plan[0], "(repo=? AND file=?)") {
		t.Fatalf("per-file relation delete is not an indexed search: %q", plan)
	}
}

func TestErrNewerSchemaRejectedWithoutMutation(t *testing.T) {
	path := filepath.Join(t.TempDir(), "future.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := db.Exec(fmt.Sprintf("INSERT INTO symbols(id,repo,file,name,kind,line,signature,terms) VALUES('keep','repo','f.go','Keep','func',1,'func Keep()','keep'); PRAGMA user_version=%d", SchemaVersion+1)); err != nil {
		t.Fatal(err)
	}
	db.Close()

	if reopened, err := Open(path); !errors.Is(err, ErrNewerSchema) {
		if reopened != nil {
			reopened.Close()
		}
		t.Fatalf("expected ErrNewerSchema, got %v", err)
	}

	// Verify the newer database was neither downgraded nor mutated.
	raw, err := sql.Open("sqlite", path)
	if err != nil {
		t.Fatal(err)
	}
	defer raw.Close()
	var ver, count int
	if err := raw.QueryRow("PRAGMA user_version").Scan(&ver); err != nil || ver != SchemaVersion+1 {
		t.Fatalf("user_version altered: %d %v", ver, err)
	}
	if err := raw.QueryRow("SELECT count(*) FROM symbols WHERE id='keep'").Scan(&count); err != nil || count != 1 {
		t.Fatalf("sentinel row altered: %d %v", count, err)
	}
}

func TestSQLiteURICrossPlatformFormatting(t *testing.T) {
	for _, tc := range []struct {
		path  string
		query string
		want  string
	}{
		{"/tmp/my project/a#1?b%2/graph.db", "mode=ro", "file:///tmp/my%20project/a%231%3Fb%252/graph.db?mode=ro"},
		{`C:\Users\Alice Smith\proj#1\graph.db`, "mode=ro", "file:///C:/Users/Alice%20Smith/proj%231/graph.db?mode=ro"},
		{`\\?\C:\Users\Alice Smith\graph.db`, "mode=ro", "file:///C:/Users/Alice%20Smith/graph.db?mode=ro"},
		{`\\server\share\my dir\graph.db`, "mode=ro", "file://server/share/my%20dir/graph.db?mode=ro"},
		{`//server/share/my dir/graph.db`, "mode=ro", "file://server/share/my%20dir/graph.db?mode=ro"},
		{`\\?\UNC\server\share\my dir\graph.db`, "mode=ro", "file://server/share/my%20dir/graph.db?mode=ro"},
	} {
		if got := formatSQLiteFileURI(tc.path, tc.query); got != tc.want {
			t.Errorf("formatSQLiteFileURI(%q, %q) = %q, want %q", tc.path, tc.query, got, tc.want)
		}
	}
	// Real open with spaces and URI-reserved characters in the path.
	name := "my repo #1?%2"
	if runtime.GOOS == "windows" {
		// '?' is not allowed in Windows file names; the URI formatting above
		// covers it.
		name = "my repo #1%2"
	}
	specialDir := filepath.Join(t.TempDir(), name)
	if err := os.MkdirAll(specialDir, 0700); err != nil {
		t.Fatal(err)
	}
	db, err := Open(filepath.Join(specialDir, "graph.db"))
	if err != nil {
		t.Fatalf("Open special path: %v", err)
	}
	db.Close()
}

func TestOpenAllowsConcurrentReadersWithActiveWriter(t *testing.T) {
	path := filepath.Join(t.TempDir(), "graph.db")
	db, err := Open(path)
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	if _, err := db.Exec("INSERT INTO symbols(id,repo,file,name,kind,line,signature,terms) VALUES('s1','r','a.go','Alpha','func',1,'func Alpha()','alpha')"); err != nil {
		t.Fatal(err)
	}
	tx, err := db.Begin()
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if _, err := tx.Exec("INSERT INTO symbols(id,repo,file,name,kind,line,signature,terms) VALUES('s2','r','b.go','Beta','func',1,'func Beta()','beta')"); err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	errs := make(chan error, 8)
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			var count int
			if err := db.QueryRow("SELECT COUNT(*) FROM symbols").Scan(&count); err != nil {
				errs <- err
				return
			}
			if count != 1 {
				errs <- fmt.Errorf("reader saw %d symbols while write tx open, want 1", count)
			}
		}()
	}
	wg.Wait()
	close(errs)
	for err := range errs {
		t.Fatalf("concurrent WAL read failed: %v", err)
	}
}
