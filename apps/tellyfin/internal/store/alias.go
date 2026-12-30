package store

import (
	"context"
	"database/sql"
	"errors"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
)

// SaveMedia stores a title and returns its id. A TMDB title is stored once (its name is
// kept current); a title without a TMDB id gets a row of its own each time.
func (s *Store) SaveMedia(ctx context.Context, t media.Title) (int64, error) {
	var id int64
	err := s.db.QueryRowContext(ctx, `
		INSERT INTO media (kind, tmdb_id, imdb_id, title, original_title, year, language, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?)
		ON CONFLICT (kind, tmdb_id) DO UPDATE SET title = excluded.title, original_title = excluded.original_title,
			year = excluded.year, language = excluded.language, imdb_id = COALESCE(excluded.imdb_id, imdb_id)
		RETURNING id`,
		t.Kind, nullInt(t.IDs.TMDB), nullString(t.IDs.IMDB), t.Name, t.OriginalName, t.Year, t.Language, s.now().Unix()).Scan(&id)
	return id, err
}

// Alias sources: a link or choice you gave, or a clear TMDB match.
const (
	AliasUser = "user"
	AliasTMDB = "tmdb"
)

// Learn records that a normalized name means t. A name you taught wins over one TMDB gave.
func (s *Store) Learn(ctx context.Context, name string, t media.Title, source string) error {
	id, err := s.SaveMedia(ctx, t)
	if err != nil {
		return err
	}
	if source == AliasUser { // your answer replaces what TMDB said this name was
		if _, err := s.db.ExecContext(ctx, `DELETE FROM alias WHERE normalized_name = ? AND source = 'tmdb'
			AND media_id IN (SELECT id FROM media WHERE kind = ?)`, name, t.Kind); err != nil {
			return err
		}
	}
	_, err = s.db.ExecContext(ctx, `
		INSERT INTO alias (normalized_name, media_id, source, created_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (normalized_name, media_id) DO UPDATE SET source = CASE WHEN excluded.source = 'user' THEN 'user' ELSE source END`,
		name, id, source, s.now().Unix())
	return err
}

// FindAlias returns the titles of this kind a normalized name is known as.
func (s *Store) FindAlias(ctx context.Context, name string, kind media.Kind) ([]media.Title, error) {
	return s.titles(ctx, `SELECT `+mediaColumns+` FROM alias a JOIN media m ON m.id = a.media_id
		WHERE a.normalized_name = ? AND m.kind = ? ORDER BY a.source = 'user' DESC, a.created_at DESC`, name, kind)
}

// AliasesOf returns the normalized names a title is known by.
func (s *Store) AliasesOf(ctx context.Context, t media.Title) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT a.normalized_name FROM alias a JOIN media m ON m.id = a.media_id
		WHERE m.kind = ? AND m.tmdb_id = ?`, t.Kind, t.IDs.TMDB)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var n string
		if err := rows.Scan(&n); err != nil {
			return nil, err
		}
		out = append(out, n)
	}
	return out, rows.Err()
}

// Alias is a learned name, for /alias.
type Alias struct {
	Name   string
	Title  media.Title
	Source string
}

// Aliases lists learned names, newest first.
func (s *Store) Aliases(ctx context.Context, limit int) ([]Alias, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT a.normalized_name, a.source, `+mediaColumns+`
		FROM alias a JOIN media m ON m.id = a.media_id ORDER BY a.created_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Alias
	for rows.Next() {
		var a Alias
		dest := append([]any{&a.Name, &a.Source}, mediaDest(&a.Title)...)
		if err := rows.Scan(dest...); err != nil {
			return nil, err
		}
		out = append(out, a)
	}
	return out, rows.Err()
}

// ForgetAlias removes a learned name; it returns how many titles it meant.
func (s *Store) ForgetAlias(ctx context.Context, name string) (int, error) {
	res, err := s.db.ExecContext(ctx, `DELETE FROM alias WHERE normalized_name = ?`, name)
	if err != nil {
		return 0, err
	}
	n, err := res.RowsAffected()
	return int(n), err
}

const mediaColumns = `m.id, m.kind, IFNULL(m.tmdb_id, 0), IFNULL(m.imdb_id, ''), m.title, IFNULL(m.original_title, ''),
	IFNULL(m.year, 0), IFNULL(m.language, '')`

func mediaDest(t *media.Title) []any {
	return []any{&t.ID, &t.Kind, &t.IDs.TMDB, &t.IDs.IMDB, &t.Name, &t.OriginalName, &t.Year, &t.Language}
}

func (s *Store) titles(ctx context.Context, query string, args ...any) ([]media.Title, error) {
	rows, err := s.db.QueryContext(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []media.Title
	for rows.Next() {
		var t media.Title
		if err := rows.Scan(mediaDest(&t)...); err != nil {
			return nil, err
		}
		out = append(out, t)
	}
	return out, rows.Err()
}

func (s *Store) title(ctx context.Context, id int64) (media.Title, error) {
	var t media.Title
	err := s.db.QueryRowContext(ctx, `SELECT `+mediaColumns+` FROM media m WHERE m.id = ?`, id).Scan(mediaDest(&t)...)
	if errors.Is(err, sql.ErrNoRows) {
		return t, ErrNotFound
	}
	return t, err
}
