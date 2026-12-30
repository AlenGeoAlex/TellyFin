package jobs

import (
	"context"
	"errors"
	"fmt"

	"github.com/riverqueue/river/rivertype"
)

// Cancel stops a job that has not finished. A running job's context is cancelled and it
// ends as cancelled. A parked job's question is dropped.
func (r *Runner) Cancel(ctx context.Context, id int64) error {
	client, err := r.riverClient()
	if err != nil {
		return err
	}
	row, err := client.JobCancel(ctx, id)
	if err != nil {
		return notFound(id, err)
	}
	if row.State == rivertype.JobStateCompleted || row.State == rivertype.JobStateDiscarded {
		return fmt.Errorf("job %d already %s: %w", id, row.State, ErrNotFound)
	}
	if err := r.store.ClearInput(ctx, id); err != nil {
		r.log.Error("clearing question of cancelled job failed", "job", id, "err", err)
	}
	r.mu.Lock() // stop it now if it is running here, rather than when River notices
	if e := r.running[id]; e != nil {
		e.cancel(ErrCancelled)
	}
	r.mu.Unlock()
	return nil
}

// Retry queues a cancelled, discarded or waiting job again, at once. A discarded job gets
// one more attempt. A running job is left alone.
func (r *Runner) Retry(ctx context.Context, id int64) error {
	client, err := r.riverClient()
	if err != nil {
		return err
	}
	row, err := client.JobRetry(ctx, id)
	if err != nil {
		return notFound(id, err)
	}
	if row.State == rivertype.JobStateRunning {
		return fmt.Errorf("job %d is running: %w", id, ErrNotFound)
	}
	return nil
}

func notFound(id int64, err error) error {
	if errors.Is(err, rivertype.ErrNotFound) {
		return fmt.Errorf("job %d: %w", id, ErrNotFound)
	}
	return err
}
