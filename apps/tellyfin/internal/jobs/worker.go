package jobs

import (
	"context"
	"encoding/json"
	"fmt"
	"time"

	"github.com/riverqueue/river"
)

// worker adapts a Handler[P] to River. River already turns a panic into a failed attempt
// with the stack in the job's errors, so there is no recover here.
type worker[P any] struct {
	river.WorkerDefaults[args]
	r    *Runner
	spec Spec
	h    Handler[P]
}

// NextRetry applies the spec's backoff after a failed attempt.
func (w *worker[P]) NextRetry(job *river.Job[args]) time.Time {
	return time.Now().Add(w.spec.Backoff(job.Attempt))
}

func (w *worker[P]) Work(ctx context.Context, job *river.Job[args]) error {
	log := w.r.log.With("kind", w.spec.Kind, "job", job.ID, "attempt", job.Attempt)

	raw := job.Args.Payload
	if answer, ok, err := w.r.store.InputAnswer(ctx, job.ID); err != nil {
		return fmt.Errorf("read answer: %w", err)
	} else if ok {
		raw = answer
	}
	var payload P
	if err := json.Unmarshal(raw, &payload); err != nil {
		return river.JobCancel(fmt.Errorf("decode payload: %w", err))
	}

	ctx, cancel := context.WithCancelCause(ctx)
	defer cancel(nil)
	if w.spec.Timeout > 0 {
		var stop context.CancelFunc
		ctx, stop = context.WithTimeoutCause(ctx, w.spec.Timeout, errTimeout)
		defer stop()
	}
	e := w.r.track(job.ID, w.spec.Kind, job.Attempt, job.MaxAttempts, cancel)
	defer w.r.untrack(job.ID)
	if w.spec.StallTimeout > 0 {
		go watchStall(ctx, e, w.spec.StallTimeout)
	}

	log.Info("job started")
	return w.r.outcome(ctx, job.ID, w.h.Handle(ctx, e, payload), log)
}

// watchStall cancels an attempt whose handler has not called Progress for longer than limit.
// It replaces the old bot's disconnect-and-reconnect stall checker.
func watchStall(ctx context.Context, e *execution, limit time.Duration) {
	tick := time.NewTicker(max(limit/4, 10*time.Millisecond))
	defer tick.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-tick.C:
			if time.Since(time.Unix(0, e.lastProgress.Load())) > limit {
				e.cancel(errStalled)
				return
			}
		}
	}
}
