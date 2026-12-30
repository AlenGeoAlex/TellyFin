package store

import (
	"context"
	"io/fs"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

// clock is a settable time source shared by a test and its store.
type clock struct{ t time.Time }

func (c *clock) now() time.Time               { return c.t }
func newClock() *clock                        { return &clock{t: time.Unix(1_800_000_000, 0)} }
func dbPath(t *testing.T) string              { return filepath.Join(t.TempDir(), "test.db") }
func openAt(t *testing.T, path string) *Store { return must(Open(context.Background(), path))(t) }

func must[T any](v T, err error) func(*testing.T) T {
	return func(t *testing.T) T {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return v
	}
}

func open(t *testing.T) (*Store, *clock) {
	t.Helper()
	s := openAt(t, dbPath(t))
	t.Cleanup(func() { _ = s.Close() })
	c := newClock()
	s.now = c.now
	return s, c
}

func TestMigrationsAreIdempotent(t *testing.T) {
	path := dbPath(t)
	openAt(t, path).Close()
	s := openAt(t, path) // second open must skip the applied migration
	defer s.Close()

	files, _ := fs.Glob(migrations, "migrations/*.sql")
	var n int
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM schema_migration`).Scan(&n); err != nil || n != len(files) {
		t.Fatalf("want %d migration rows, one per file, got %d (%v)", len(files), n, err)
	}
	if err := s.db.QueryRow(`SELECT COUNT(*) FROM river_job`).Scan(&n); err != nil {
		t.Fatalf("river tables missing: %v", err)
	}
}

func TestRefusesNewerDatabase(t *testing.T) {
	path := dbPath(t)
	s := openAt(t, path)
	if _, err := s.db.Exec(`INSERT INTO schema_migration VALUES ('9999_future', 0)`); err != nil {
		t.Fatal(err)
	}
	s.Close()

	if _, err := Open(context.Background(), path); err == nil || !strings.Contains(err.Error(), "newer version") {
		t.Fatalf("want a newer-version error, got %v", err)
	}
}

func TestPragmas(t *testing.T) {
	s, _ := open(t)
	var mode string
	var fk int
	if err := s.db.QueryRow(`PRAGMA journal_mode`).Scan(&mode); err != nil || mode != "wal" {
		t.Fatalf("journal_mode = %q (%v)", mode, err)
	}
	if err := s.db.QueryRow(`PRAGMA foreign_keys`).Scan(&fk); err != nil || fk != 1 {
		t.Fatalf("foreign_keys = %d (%v)", fk, err)
	}
}

func TestTrigramSearch(t *testing.T) {
	s, _ := open(t)
	if _, err := s.db.Exec(`INSERT INTO release_fts (rowid, title, file_name) VALUES (1, 'Manjummel Boys', 'Manjummel.Boys.2024.1080p.mkv')`); err != nil {
		t.Fatal(err)
	}
	var id int64
	if err := s.db.QueryRow(`SELECT rowid FROM release_fts WHERE release_fts MATCH '"mmel bo"'`).Scan(&id); err != nil || id != 1 {
		t.Fatalf("substring search failed: id=%d err=%v", id, err)
	}
}
