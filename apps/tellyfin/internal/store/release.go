package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
)

// NewRelease is a file found in a Telegram chat, with what its name says.
type NewRelease struct {
	ChatID     int64
	MessageID  int
	DocumentID int64 // the same file forwarded anywhere keeps its document id
	GroupedID  int64
	PostedAt   time.Time

	FileName string
	Caption  string
	Size     int64
	Duration time.Duration

	ParsedFrom   string // "name" or "caption"
	Kind         string // "movie" or "episode"
	Title        string
	Year         int
	Season       int
	Episode      int
	EpisodeLast  int
	Resolution   string
	Codec        string
	Source       string
	Languages    []string
	ReleaseGroup string
}

// AddRelease stores a file and where it was posted. A message already stored is skipped;
// a file already known from elsewhere (same document id) gets this message as one more
// source. added is true only when the file itself is new.
func (s *Store) AddRelease(ctx context.Context, r NewRelease) (id int64, added bool, err error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, false, err
	}
	defer func() { _ = tx.Rollback() }()

	err = tx.QueryRowContext(ctx, `SELECT release_id FROM release_source WHERE chat_id = ? AND message_id = ?`,
		r.ChatID, r.MessageID).Scan(&id)
	if err == nil {
		return id, false, nil
	} else if !errors.Is(err, sql.ErrNoRows) {
		return 0, false, err
	}

	docID := ""
	if r.DocumentID != 0 {
		docID = strconv.FormatInt(r.DocumentID, 10)
		err = tx.QueryRowContext(ctx, `SELECT release_id FROM release_source WHERE file_unique_id = ? LIMIT 1`, docID).Scan(&id)
		if err != nil && !errors.Is(err, sql.ErrNoRows) {
			return 0, false, err
		}
	}
	if id == 0 {
		if id, err = insertRelease(ctx, tx, r, s.now()); err != nil {
			return 0, false, err
		}
		added = true
	}

	_, err = tx.ExecContext(ctx, `
		INSERT INTO release_source (release_id, type, chat_id, message_id, file_unique_id, grouped_id, posted_at, created_at)
		VALUES (?, 'telegram', ?, ?, ?, ?, ?, ?)`,
		id, r.ChatID, r.MessageID, nullString(docID), nullInt(r.GroupedID), r.PostedAt.Unix(), s.now().Unix())
	if err != nil {
		return 0, false, err
	}
	return id, added, tx.Commit()
}

func insertRelease(ctx context.Context, tx *sql.Tx, r NewRelease, now time.Time) (int64, error) {
	res, err := tx.ExecContext(ctx, `
		INSERT INTO release (file_name, caption, size, duration, resolution, codec, source_tag, audio_langs,
			release_group, parsed_from, parsed_kind, parsed_title, parsed_year, parsed_season,
			parsed_episode, parsed_episode_last, title_key, created_at)
		VALUES (?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?, ?)`,
		r.FileName, nullString(r.Caption), r.Size, int64(r.Duration.Seconds()), nullString(r.Resolution),
		nullString(r.Codec), nullString(r.Source), nullString(strings.Join(r.Languages, ",")),
		nullString(r.ReleaseGroup), nullString(r.ParsedFrom), nullString(r.Kind), r.Title, nullInt(r.Year),
		nullInt(r.Season), nullInt(r.Episode), nullInt(r.EpisodeLast), nullString(media.Normalize(r.Title)), now.Unix())
	if err != nil {
		return 0, err
	}
	id, err := res.LastInsertId()
	if err != nil {
		return 0, err
	}
	_, err = tx.ExecContext(ctx, `INSERT INTO release_fts (rowid, title, aliases, file_name, caption) VALUES (?, ?, '', ?, ?)`,
		id, r.Title, r.FileName, r.Caption)
	return id, err
}

func nullInt[T int | int64](v T) any {
	if v == 0 {
		return nil
	}
	return v
}

// ReleaseFile is what a download needs of a release: its name and size, and the places it
// can be fetched from, newest post first.
type ReleaseFile struct {
	ID        int64
	FileName  string
	Caption   string
	Size      int64
	Locations []media.Location
}

// ReleaseFile returns a release with its active Telegram locations, or ErrNotFound.
func (s *Store) ReleaseFile(ctx context.Context, id int64) (ReleaseFile, error) {
	r := ReleaseFile{ID: id}
	err := s.db.QueryRowContext(ctx, `SELECT file_name, IFNULL(caption, ''), IFNULL(size, 0) FROM release WHERE id = ?`, id).
		Scan(&r.FileName, &r.Caption, &r.Size)
	if errors.Is(err, sql.ErrNoRows) {
		return r, fmt.Errorf("file #%d: %w", id, ErrNotFound)
	} else if err != nil {
		return r, err
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT rs.chat_id, IFNULL(c.access_hash, 0), rs.message_id, IFNULL(rs.file_unique_id, '')
		FROM release_source rs LEFT JOIN channel c ON c.id = rs.chat_id
		WHERE rs.release_id = ? AND rs.type = 'telegram' AND rs.status = 'active'
		ORDER BY rs.posted_at DESC`, id)
	if err != nil {
		return r, err
	}
	defer rows.Close()
	for rows.Next() {
		loc := media.Location{Type: media.LocationTelegram}
		if err := rows.Scan(&loc.ChatID, &loc.AccessHash, &loc.MessageID, &loc.FileUniqueID); err != nil {
			return r, err
		}
		r.Locations = append(r.Locations, loc)
	}
	return r, rows.Err()
}

// SourceGone marks a Telegram post as no longer holding its file, so it is not tried again.
func (s *Store) SourceGone(ctx context.Context, chatID int64, messageID int) error {
	_, err := s.db.ExecContext(ctx, `UPDATE release_source SET status = 'dead', last_checked_at = ?
		WHERE chat_id = ? AND message_id = ?`, time.Now().Unix(), chatID, messageID)
	return err
}
