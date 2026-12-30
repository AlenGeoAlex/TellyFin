package jobs

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"time"

	"github.com/riverqueue/river"
)

// outcome turns a handler's result into what River should do with the job:
//
//	nil            completed
//	shutdown       snoozed for 0s: back in the queue, attempt not counted
//	NeedsInput     question saved, job cancelled until you answer
//	Permanent      cancelled, no retries
//	RetryAfter     snoozed for the given time, attempt not counted
//	anything else  failed; River retries after NextRetry, or discards it after MaxAttempts
func (r *Runner) outcome(ctx context.Context, id int64, err error, log *slog.Logger) error {
	sctx, stop := context.WithTimeout(context.WithoutCancel(ctx), 10*time.Second)
	defer stop()

	var later *retryAfterError
	switch {
	case err == nil:
		log.Info("job done")
		if cerr := r.store.ClearInput(sctx, id); cerr != nil {
			log.Error("clearing answer failed", "err", cerr)
		}
		return nil
	case r.stopping.Load():
		log.Info("job interrupted by shutdown, back in the queue")
		return river.JobSnooze(0)
	case IsNeedsInput(err):
		if serr := r.store.AskInput(sctx, id, err.Error()); serr != nil {
			return fmt.Errorf("park job: %w", serr)
		}
		log.Info("job needs input", "question", err)
		return river.JobCancel(err)
	case IsPermanent(err):
		log.Error("job failed permanently", "err", err)
		return river.JobCancel(err)
	case errors.As(err, &later):
		log.Warn("job will retry later", "err", err, "after", later.after)
		return river.JobSnooze(later.after)
	}

	if ctx.Err() != nil && errors.Is(context.Cause(ctx), ErrCancelled) {
		log.Info("job cancelled")
		return river.JobCancel(ErrCancelled)
	}
	if cause := context.Cause(ctx); ctx.Err() != nil && (errors.Is(cause, errTimeout) || errors.Is(cause, errStalled)) {
		err = fmt.Errorf("%w (handler returned: %v)", cause, err)
	}
	log.Warn("job failed", "err", err)
	return err
}
