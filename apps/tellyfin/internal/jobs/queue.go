package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
)

// Queue enqueues jobs of one kind with a payload of the handler's type.
type Queue[P any] struct {
	r    *Runner
	spec Spec
}

type EnqueueOptions struct {
	// Priority: positive runs before normal (0) work, negative after.
	Priority int
	// ParentID links the job to the job that created it, such as a DLC unpack and its
	// downloads. It is kept in the job's River metadata as parent_id.
	ParentID int64
	// DedupeKey makes enqueueing the same unfinished work twice return the existing job.
	DedupeKey string
}

// unfinished are the states in which a dedupe key blocks a second job. Finished jobs
// (completed, cancelled, discarded) do not, so the same work can be queued again.
var unfinished = []rivertype.JobState{
	rivertype.JobStateAvailable, rivertype.JobStatePending, rivertype.JobStateRunning,
	rivertype.JobStateScheduled, rivertype.JobStateRetryable,
}

// Enqueue stores a job. created is false when the dedupe key matched an unfinished job,
// whose id is returned instead.
func (q *Queue[P]) Enqueue(ctx context.Context, payload P, opts EnqueueOptions) (id int64, created bool, err error) {
	raw, err := json.Marshal(payload)
	if err != nil {
		return 0, false, fmt.Errorf("encode payload: %w", err)
	}
	client, err := q.r.riverClient()
	if err != nil {
		return 0, false, err
	}

	io := &river.InsertOpts{Queue: q.spec.Kind, MaxAttempts: q.spec.MaxAttempts, Priority: riverPriority(opts.Priority)}
	if opts.ParentID != 0 {
		io.Metadata, _ = json.Marshal(map[string]int64{"parent_id": opts.ParentID})
	}
	if opts.DedupeKey != "" {
		io.UniqueOpts = river.UniqueOpts{ByArgs: true, ByState: unfinished}
	}
	res, err := client.Insert(ctx, args{kind: q.spec.Kind, Payload: raw, Dedupe: opts.DedupeKey}, io)
	if err != nil {
		return 0, false, err
	}
	return res.Job.ID, !res.UniqueSkippedAsDuplicate, nil
}

// Answer stores a new payload for a parked (or cancelled, discarded) job and queues it again,
// such as the title you picked for a file that could not be identified.
func (q *Queue[P]) Answer(ctx context.Context, id int64, payload P) error {
	raw, err := json.Marshal(payload)
	if err != nil {
		return fmt.Errorf("encode payload: %w", err)
	}
	if err := q.r.store.AnswerInput(ctx, id, raw); err != nil {
		return err
	}
	if err := q.r.Retry(ctx, id); err != nil {
		_ = q.r.store.ClearInput(ctx, id)
		return err
	}
	return nil
}

// Waiting is a job of the queue that has not started yet, or is waiting to be retried.
type Waiting[P any] struct {
	ID      int64
	Payload P
	Retry   bool      // failed before and waits for its next attempt
	At      time.Time // when it may run
}

// Waiting lists the queue's jobs that are not running or finished, next first, at most limit.
func (q *Queue[P]) Waiting(ctx context.Context, limit int) ([]Waiting[P], error) {
	client, err := q.r.riverClient()
	if err != nil {
		return nil, err
	}
	res, err := client.JobList(ctx, river.NewJobListParams().Queues(q.spec.Kind).
		States(rivertype.JobStateAvailable, rivertype.JobStateScheduled, rivertype.JobStateRetryable).
		OrderBy(river.JobListOrderByScheduledAt, river.SortOrderAsc).First(limit))
	if err != nil {
		return nil, err
	}
	out := make([]Waiting[P], 0, len(res.Jobs))
	for _, row := range res.Jobs {
		var a args
		w := Waiting[P]{ID: row.ID, Retry: row.State == rivertype.JobStateRetryable, At: row.ScheduledAt}
		if json.Unmarshal(row.EncodedArgs, &a) != nil || json.Unmarshal(a.Payload, &w.Payload) != nil {
			continue // a payload this version cannot read; the worker will cancel it
		}
		out = append(out, w)
	}
	return out, nil
}

// riverPriority maps our "higher is sooner" to River's 1 (first) to 4 (last).
func riverPriority(p int) int {
	switch {
	case p > 0:
		return 1
	case p < 0:
		return 3
	}
	return 2
}
