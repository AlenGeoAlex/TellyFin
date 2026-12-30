package store

import (
	"context"
	"database/sql"
	"strconv"
	"strings"
	"time"
)

// Channel is a Telegram channel or group TellyFin knows.
type Channel struct {
	ID         int64
	AccessHash int64
	Username   string
	Title      string
	Indexed    bool
	DropIn     bool // files posted in it are downloaded
	// BackfillCursor: the backfill continues below this message id; 0 means from the newest.
	// BackfillDone is true once the channel's first message was reached.
	BackfillCursor int
	BackfillDone   bool
	LastMessageID  int
	Releases       int       // files indexed from it
	LastPostedAt   time.Time // when its newest indexed file was posted; zero without files
}

// BackfillShare is how much of the channel's history the backfill has read, 0..1. It walks
// down from the newest message, and message ids count up from 1 within a channel, so the
// share of ids left behind is a fair measure.
func (c Channel) BackfillShare() float64 {
	switch {
	case c.BackfillDone:
		return 1
	case c.BackfillCursor <= 0 || c.LastMessageID <= 0:
		return 0
	}
	return min(1, float64(c.LastMessageID-c.BackfillCursor)/float64(c.LastMessageID))
}

// SaveChannel stores a channel's current name and access hash, keeping its index state.
func (s *Store) SaveChannel(ctx context.Context, c Channel) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO channel (id, access_hash, username, title, updated_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (id) DO UPDATE SET access_hash = excluded.access_hash,
			username = excluded.username, title = excluded.title, updated_at = excluded.updated_at`,
		c.ID, c.AccessHash, nullString(c.Username), c.Title, s.now().Unix())
	return err
}

// SetIndexed opts a channel in or out. Opting in starts its backfill from the newest message
// if it never ran; opting out keeps the files already indexed.
func (s *Store) SetIndexed(ctx context.Context, id int64, on bool) error {
	q := `UPDATE channel SET indexed = 0, updated_at = ? WHERE id = ?`
	if on {
		q = `UPDATE channel SET indexed = 1, updated_at = ?,
			backfill_cursor = CASE WHEN last_message_id = 0 THEN 0 ELSE backfill_cursor END WHERE id = ?`
	}
	return s.affectOne(s.db.ExecContext(ctx, q, s.now().Unix(), id))
}

// SetDropIn opts a channel in or out as a drop channel.
func (s *Store) SetDropIn(ctx context.Context, id int64, on bool) error {
	return s.affectOne(s.db.ExecContext(ctx, `UPDATE channel SET drop_in = ?, updated_at = ? WHERE id = ?`,
		on, s.now().Unix(), id))
}

// DropChannels lists the drop channels.
func (s *Store) DropChannels(ctx context.Context) ([]Channel, error) {
	return s.channels(ctx, `WHERE c.drop_in = 1`)
}

// MatchChannel finds a channel in list by id, @username or t.me link.
func MatchChannel(list []Channel, ref string) (Channel, bool) {
	ref = strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(strings.TrimSpace(ref), "https://"), "t.me/"), "@")
	id, _ := strconv.ParseInt(strings.TrimPrefix(ref, "-100"), 10, 64)
	for _, ch := range list {
		if (id != 0 && ch.ID == id) || (ch.Username != "" && strings.EqualFold(ch.Username, ref)) {
			return ch, true
		}
	}
	return Channel{}, false
}

// SetBackfillCursor records backfill progress; done marks the channel's history complete.
func (s *Store) SetBackfillCursor(ctx context.Context, id int64, below int, done bool) error {
	var cursor any = below
	if done {
		cursor = nil
	}
	_, err := s.db.ExecContext(ctx, `UPDATE channel SET backfill_cursor = ?, updated_at = ? WHERE id = ?`,
		cursor, s.now().Unix(), id)
	return err
}

// SeenMessage raises a channel's newest indexed message id; it never moves backwards.
func (s *Store) SeenMessage(ctx context.Context, id int64, messageID int) error {
	_, err := s.db.ExecContext(ctx, `UPDATE channel SET last_message_id = MAX(last_message_id, ?) WHERE id = ?`,
		messageID, id)
	return err
}

// GetChannel returns one channel, or ErrNotFound.
func (s *Store) GetChannel(ctx context.Context, id int64) (Channel, error) {
	list, err := s.channels(ctx, `WHERE c.id = ?`, id)
	if err != nil {
		return Channel{}, err
	}
	if len(list) == 0 {
		return Channel{}, ErrNotFound
	}
	return list[0], nil
}

// Channels lists every channel that is indexed, a drop channel, or has files indexed.
func (s *Store) Channels(ctx context.Context) ([]Channel, error) {
	return s.channels(ctx, `WHERE c.indexed = 1 OR c.drop_in = 1
		OR EXISTS (SELECT 1 FROM release_source rs WHERE rs.chat_id = c.id)`)
}

// IndexedChannels lists the channels opted in, with how many files each has.
func (s *Store) IndexedChannels(ctx context.Context) ([]Channel, error) {
	return s.channels(ctx, `WHERE c.indexed = 1`)
}

func (s *Store) channels(ctx context.Context, where string, args ...any) ([]Channel, error) {
	rows, err := s.db.QueryContext(ctx, `
		SELECT c.id, c.access_hash, IFNULL(c.username, ''), c.title, c.indexed, c.drop_in, c.backfill_cursor, c.last_message_id,
			(SELECT COUNT(*) FROM release_source rs WHERE rs.chat_id = c.id),
			(SELECT IFNULL(MAX(rs.posted_at), 0) FROM release_source rs WHERE rs.chat_id = c.id)
		FROM channel c `+where+` ORDER BY c.title`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []Channel
	for rows.Next() {
		var c Channel
		var cursor sql.NullInt64
		var posted int64
		if err := rows.Scan(&c.ID, &c.AccessHash, &c.Username, &c.Title, &c.Indexed, &c.DropIn, &cursor, &c.LastMessageID,
			&c.Releases, &posted); err != nil {
			return nil, err
		}
		if posted > 0 {
			c.LastPostedAt = time.Unix(posted, 0)
		}
		c.BackfillCursor, c.BackfillDone = int(cursor.Int64), !cursor.Valid
		out = append(out, c)
	}
	return out, rows.Err()
}

func (s *Store) affectOne(res sql.Result, err error) error {
	if err != nil {
		return err
	}
	if n, err := res.RowsAffected(); err != nil {
		return err
	} else if n == 0 {
		return ErrNotFound
	}
	return nil
}

func nullString(v string) any {
	if v == "" {
		return nil
	}
	return v
}
