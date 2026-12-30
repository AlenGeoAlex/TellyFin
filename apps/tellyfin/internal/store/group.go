package store

import (
	"context"
	"database/sql"
	"errors"
	"time"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
)

// Group is a show whose episodes you are sending (/group).
type Group struct {
	ID       int64
	Title    media.Title
	LastUsed time.Time
	Closed   bool
}

// GroupFile is a file sent while a group was open.
type GroupFile struct {
	GroupID   int64
	N         int
	Name      string
	MessageID int
	StatusID  int
	JobID     int64
	State     string // "in", "alone" (left to identify on its own) or "removed"
	Placed    string // where it was filed, "" until then
}

// OpenGroup closes any open group and opens one for t.
func (s *Store) OpenGroup(ctx context.Context, t media.Title) (Group, error) {
	id, err := s.SaveMedia(ctx, t)
	if err != nil {
		return Group{}, err
	}
	now := s.now()
	if _, err := s.db.ExecContext(ctx, `UPDATE file_group SET closed_at = ? WHERE closed_at IS NULL`, now.Unix()); err != nil {
		return Group{}, err
	}
	var gid int64
	err = s.db.QueryRowContext(ctx, `INSERT INTO file_group (media_id, opened_at, last_used_at) VALUES (?, ?, ?) RETURNING id`,
		id, now.Unix(), now.Unix()).Scan(&gid)
	t.ID = id
	return Group{ID: gid, Title: t, LastUsed: now}, err
}

// LatestGroup returns the last group opened. Closed is set when it was closed, or has had
// no file for idle.
func (s *Store) LatestGroup(ctx context.Context, idle time.Duration) (Group, bool, error) {
	var g Group
	var mediaID, last int64
	var closed sql.NullInt64
	err := s.db.QueryRowContext(ctx, `SELECT id, media_id, last_used_at, closed_at FROM file_group ORDER BY id DESC LIMIT 1`).
		Scan(&g.ID, &mediaID, &last, &closed)
	if errors.Is(err, sql.ErrNoRows) {
		return g, false, nil
	}
	if err != nil {
		return g, false, err
	}
	g.LastUsed = time.Unix(last, 0)
	g.Closed = closed.Valid || s.now().Sub(g.LastUsed) > idle
	g.Title, err = s.title(ctx, mediaID)
	return g, err == nil, err
}

// CloseGroup closes the open group, if any.
func (s *Store) CloseGroup(ctx context.Context) error {
	_, err := s.db.ExecContext(ctx, `UPDATE file_group SET closed_at = ? WHERE closed_at IS NULL`, s.now().Unix())
	return err
}

// AddToGroup numbers a file into the group and keeps the group open.
func (s *Store) AddToGroup(ctx context.Context, groupID int64, name string, messageID int) (int, error) {
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return 0, err
	}
	defer tx.Rollback()
	var n int
	if err := tx.QueryRowContext(ctx, `
		INSERT INTO group_file (group_id, n, name, message_id)
		VALUES (?, (SELECT IFNULL(MAX(n), 0) + 1 FROM group_file WHERE group_id = ?), ?, ?) RETURNING n`,
		groupID, groupID, name, messageID).Scan(&n); err != nil {
		return 0, err
	}
	if _, err := tx.ExecContext(ctx, `UPDATE file_group SET last_used_at = ? WHERE id = ?`, s.now().Unix(), groupID); err != nil {
		return 0, err
	}
	return n, tx.Commit()
}

// GroupFileQueued records a group file's download job and status message.
func (s *Store) GroupFileQueued(ctx context.Context, groupID int64, n int, jobID int64, statusID int) error {
	_, err := s.db.ExecContext(ctx, `UPDATE group_file SET job_id = ?, status_id = ? WHERE group_id = ? AND n = ?`,
		jobID, statusID, groupID, n)
	return err
}

// SetGroupFile changes a group file's state, and where it was placed when placed is not "".
func (s *Store) SetGroupFile(ctx context.Context, groupID int64, n int, state, placed string) error {
	_, err := s.db.ExecContext(ctx, `UPDATE group_file SET state = ?, placed = CASE WHEN ? = '' THEN placed ELSE ? END
		WHERE group_id = ? AND n = ?`, state, placed, placed, groupID, n)
	return err
}

const groupFileColumns = `group_id, n, name, message_id, status_id, job_id, state, placed`

func scanGroupFile(row interface{ Scan(...any) error }) (GroupFile, error) {
	var f GroupFile
	err := row.Scan(&f.GroupID, &f.N, &f.Name, &f.MessageID, &f.StatusID, &f.JobID, &f.State, &f.Placed)
	return f, err
}

func (s *Store) groupFile(ctx context.Context, query string, args ...any) (GroupFile, bool, error) {
	f, err := scanGroupFile(s.db.QueryRowContext(ctx, `SELECT `+groupFileColumns+` FROM group_file `+query, args...))
	if errors.Is(err, sql.ErrNoRows) {
		return f, false, nil
	}
	return f, err == nil, err
}

// GroupFile returns file n of a group.
func (s *Store) GroupFile(ctx context.Context, groupID int64, n int) (GroupFile, bool, error) {
	return s.groupFile(ctx, `WHERE group_id = ? AND n = ?`, groupID, n)
}

// GroupFileByMessage returns the group file whose status message (the receipt) or sent
// file is messageID.
func (s *Store) GroupFileByMessage(ctx context.Context, messageID int) (GroupFile, bool, error) {
	return s.groupFile(ctx, `WHERE status_id = ? OR message_id = ? ORDER BY group_id DESC LIMIT 1`, messageID, messageID)
}

// LastGroupFile returns the file added last to any group, that is still in it.
func (s *Store) LastGroupFile(ctx context.Context) (GroupFile, bool, error) {
	return s.groupFile(ctx, `WHERE state = 'in' ORDER BY group_id DESC, n DESC LIMIT 1`)
}

// GroupFiles lists a group's files.
func (s *Store) GroupFiles(ctx context.Context, groupID int64) ([]GroupFile, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+groupFileColumns+` FROM group_file WHERE group_id = ? ORDER BY n`, groupID)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []GroupFile
	for rows.Next() {
		f, err := scanGroupFile(rows)
		if err != nil {
			return nil, err
		}
		out = append(out, f)
	}
	return out, rows.Err()
}

// GroupTitle returns a group's show.
func (s *Store) GroupTitle(ctx context.Context, groupID int64) (media.Title, error) {
	var mediaID int64
	if err := s.db.QueryRowContext(ctx, `SELECT media_id FROM file_group WHERE id = ?`, groupID).Scan(&mediaID); err != nil {
		if errors.Is(err, sql.ErrNoRows) {
			return media.Title{}, ErrNotFound
		}
		return media.Title{}, err
	}
	return s.title(ctx, mediaID)
}
