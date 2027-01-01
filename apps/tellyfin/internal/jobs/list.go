package jobs

import (
	"context"
	"encoding/json"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
)

// Info is a job as the status page lists it, of any kind.
type Info struct {
	ID          int64
	Kind        string
	State       string // available, scheduled, retryable, completed, cancelled, discarded
	Attempt     int
	MaxAttempts int
	// Name is the payload's "name" (the file, for downloads and filing); ChannelID its
	// "channel_id" (indexing jobs). Either may be empty.
	Name      string
	ChannelID int64
	Error     string    // the last attempt's error
	At        time.Time // when it may run (waiting) or when it ended (finished)
}

// Queued lists the jobs of every kind that have not started or wait for a retry, next first.
func (r *Runner) Queued(ctx context.Context, limit int) ([]Info, error) {
	return r.list(ctx, river.NewJobListParams().
		States(rivertype.JobStateAvailable, rivertype.JobStateScheduled, rivertype.JobStateRetryable).
		OrderBy(river.JobListOrderByScheduledAt, river.SortOrderAsc).First(limit))
}

// Finished lists jobs that ended (done, cancelled or failed for good), latest first. River
// keeps done jobs for a day and the others for a week.
func (r *Runner) Finished(ctx context.Context, limit int) ([]Info, error) {
	return r.list(ctx, river.NewJobListParams().
		States(rivertype.JobStateCompleted, rivertype.JobStateCancelled, rivertype.JobStateDiscarded).
		OrderBy(river.JobListOrderByFinalizedAt, river.SortOrderDesc).First(limit))
}

func (r *Runner) list(ctx context.Context, params *river.JobListParams) ([]Info, error) {
	client, err := r.riverClient()
	if err != nil {
		return nil, err
	}
	res, err := client.JobList(ctx, params)
	if err != nil {
		return nil, err
	}
	out := make([]Info, 0, len(res.Jobs))
	for _, row := range res.Jobs {
		in := Info{ID: row.ID, Kind: row.Queue, State: string(row.State), Attempt: row.Attempt,
			MaxAttempts: row.MaxAttempts, At: row.ScheduledAt}
		if row.FinalizedAt != nil {
			in.At = *row.FinalizedAt
		}
		if n := len(row.Errors); n > 0 {
			in.Error = row.Errors[n-1].Error
		}
		var a args
		var p struct {
			Name      string `json:"name"`
			ChannelID int64  `json:"channel_id"`
		}
		if json.Unmarshal(row.EncodedArgs, &a) == nil && json.Unmarshal(a.Payload, &p) == nil {
			in.Name, in.ChannelID = p.Name, p.ChannelID
		}
		out = append(out, in)
	}
	return out, nil
}
