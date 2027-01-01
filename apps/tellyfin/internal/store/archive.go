package store

import (
	"context"
	"database/sql"
	"errors"
	"time"
)

// RememberPassword records an archive password that worked.
func (s *Store) RememberPassword(ctx context.Context, password string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO archive_password (password, used_at) VALUES (?, ?)
		ON CONFLICT (password) DO UPDATE SET used_at = excluded.used_at`, password, s.now().Unix())
	return err
}

// Passwords returns the archive passwords that worked, most recently used first.
func (s *Store) Passwords(ctx context.Context, limit int) ([]string, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT password FROM archive_password ORDER BY used_at DESC LIMIT ?`, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var p string
		if err := rows.Scan(&p); err != nil {
			return nil, err
		}
		out = append(out, p)
	}
	return out, rows.Err()
}

// Prompt is a question asked in a message.
type Prompt struct {
	Kind    string
	Payload string
}

// Ask records that the message asks a question.
func (s *Store) Ask(ctx context.Context, chatID int64, messageID int, p Prompt) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO prompt (chat_id, message_id, kind, payload, created_at) VALUES (?, ?, ?, ?, ?)
		ON CONFLICT (chat_id, message_id) DO UPDATE SET kind = excluded.kind, payload = excluded.payload`,
		chatID, messageID, p.Kind, p.Payload, s.now().Unix())
	return err
}

// Answered takes the question a message asks, if it asks one: it returns it and forgets it,
// so a question is answered once.
func (s *Store) Answered(ctx context.Context, chatID int64, messageID int) (Prompt, bool, error) {
	var p Prompt
	err := s.db.QueryRowContext(ctx, `
		DELETE FROM prompt WHERE chat_id = ? AND message_id = ? RETURNING kind, payload`, chatID, messageID).
		Scan(&p.Kind, &p.Payload)
	if errors.Is(err, sql.ErrNoRows) {
		return p, false, nil
	}
	return p, err == nil, err
}

// OpenPrompt is a question TellyFin asked in a message that no reply has answered yet.
type OpenPrompt struct {
	ChatID    int64 // 0 for Saved Messages
	MessageID int
	Kind      string
	Name      string // the file (or archive) it is about, when the payload names one
	AskedAt   time.Time
}

// OpenPrompts lists the unanswered questions, oldest first.
func (s *Store) OpenPrompts(ctx context.Context) ([]OpenPrompt, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT chat_id, message_id, kind,
		COALESCE(json_extract(payload, '$.name'), json_extract(payload, '$.set'), ''), created_at
		FROM prompt ORDER BY created_at`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []OpenPrompt
	for rows.Next() {
		var p OpenPrompt
		var at int64
		if err := rows.Scan(&p.ChatID, &p.MessageID, &p.Kind, &p.Name, &at); err != nil {
			return nil, err
		}
		p.AskedAt = time.Unix(at, 0)
		out = append(out, p)
	}
	return out, rows.Err()
}
