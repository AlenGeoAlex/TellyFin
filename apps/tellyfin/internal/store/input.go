package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"time"
)

// Question is a parked job waiting for your answer.
type Question struct {
	JobID   int64
	Text    string
	AskedAt time.Time
}

// AskInput records that a job is parked on a question, clearing any earlier answer.
func (s *Store) AskInput(ctx context.Context, jobID int64, question string) error {
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO job_input (job_id, question, asked_at) VALUES (?, ?, ?)
		ON CONFLICT (job_id) DO UPDATE SET question = excluded.question, asked_at = excluded.asked_at,
			answer = NULL, answered_at = NULL`,
		jobID, question, s.now().Unix())
	return err
}

// AnswerInput stores the payload a job should run with next. It works whether or not the job asked.
func (s *Store) AnswerInput(ctx context.Context, jobID int64, payload []byte) error {
	now := s.now().Unix()
	_, err := s.db.ExecContext(ctx, `
		INSERT INTO job_input (job_id, answer, asked_at, answered_at) VALUES (?, ?, ?, ?)
		ON CONFLICT (job_id) DO UPDATE SET answer = excluded.answer, answered_at = excluded.answered_at`,
		jobID, payload, now, now)
	return err
}

// InputAnswer returns the answer for a job, or ok=false when there is none.
func (s *Store) InputAnswer(ctx context.Context, jobID int64) (answer []byte, ok bool, err error) {
	err = s.db.QueryRowContext(ctx, `SELECT answer FROM job_input WHERE job_id = ? AND answer IS NOT NULL`, jobID).Scan(&answer)
	if errors.Is(err, sql.ErrNoRows) {
		return nil, false, nil
	}
	return answer, err == nil, err
}

// ClearInput forgets a job's question and answer, once the job is done or cancelled.
func (s *Store) ClearInput(ctx context.Context, jobID int64) error {
	_, err := s.db.ExecContext(ctx, `DELETE FROM job_input WHERE job_id = ?`, jobID)
	return err
}

// OpenQuestions lists parked jobs that have no answer yet, oldest first.
func (s *Store) OpenQuestions(ctx context.Context) ([]Question, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT job_id, question, asked_at FROM job_input WHERE answer IS NULL ORDER BY asked_at, job_id`)
	if err != nil {
		return nil, fmt.Errorf("open questions: %w", err)
	}
	defer rows.Close()

	var qs []Question
	for rows.Next() {
		var q Question
		var asked int64
		if err := rows.Scan(&q.JobID, &q.Text, &asked); err != nil {
			return nil, err
		}
		q.AskedAt = time.Unix(asked, 0)
		qs = append(qs, q)
	}
	return qs, rows.Err()
}
