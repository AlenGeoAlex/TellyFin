package jobs

import (
	"context"
	"encoding/json"
	"time"

	"github.com/riverqueue/river/riverdriver"
	"github.com/riverqueue/river/rivertype"
)

// rescueInterrupted puts jobs left "running" by a crash back in the queue before River starts.
// River's own rescuer only does this after RescueStuckJobsAfter, which is set far out so long
// downloads are never run twice. At startup nothing can really be running, because TellyFin is
// River's only client, so it is safe to rescue them all now. It uses River's own driver calls,
// the same ones River's rescuer uses. The interrupted attempt still counts, so a job that
// crashes the process every time is discarded after MaxAttempts instead of looping forever.
func (r *Runner) rescueInterrupted(ctx context.Context) (int, error) {
	exec := r.driver.GetExecutor()
	now := time.Now().UTC()
	stuck, err := exec.JobGetStuck(ctx, &riverdriver.JobGetStuckParams{Max: 10_000, StuckHorizon: now.Add(time.Second)})
	if err != nil || len(stuck) == 0 {
		return 0, err
	}

	p := &riverdriver.JobRescueManyParams{StuckHorizon: now.Add(time.Second)}
	for _, j := range stuck {
		state, finalized := rivertype.JobStateAvailable, (*time.Time)(nil)
		var meta map[string]any
		_ = json.Unmarshal(j.Metadata, &meta)
		switch {
		case meta["cancel_attempted_at"] != nil:
			state, finalized = rivertype.JobStateCancelled, &now
		case j.Attempt >= j.MaxAttempts:
			state, finalized = rivertype.JobStateDiscarded, &now
		}
		errJSON, _ := json.Marshal(rivertype.AttemptError{At: now, Attempt: j.Attempt,
			Error: "interrupted: TellyFin stopped while this job was running"})

		p.ID = append(p.ID, j.ID)
		p.Error = append(p.Error, errJSON)
		p.FinalizedAt = append(p.FinalizedAt, finalized)
		p.ScheduledAt = append(p.ScheduledAt, now)
		p.State = append(p.State, string(state))
	}
	_, err = exec.JobRescueMany(ctx, p)
	return len(stuck), err
}
