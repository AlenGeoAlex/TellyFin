package jobs

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
)

func TestCancelRunningJob(t *testing.T) {
	h := newHarness(t)
	started := make(chan struct{})
	q := h.register(Spec{}, func(ctx context.Context, _ Job, _ payload) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	})
	h.start()

	id := h.enqueue(q, 0)
	<-started
	if err := h.runner.Cancel(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	h.waitState(id, rivertype.JobStateCancelled)
}

// A cancelled running job sees ErrCancelled as its context's cause, so it can tell a
// cancel from a failure, and it knows its attempt limit.
func TestCancelCauseAndMaxAttempts(t *testing.T) {
	h := newHarness(t)
	started := make(chan struct{})
	cause := make(chan error, 1)
	q := h.register(Spec{MaxAttempts: 3}, func(ctx context.Context, job Job, _ payload) error {
		if job.MaxAttempts() != 3 {
			t.Errorf("MaxAttempts %d", job.MaxAttempts())
		}
		close(started)
		<-ctx.Done()
		cause <- context.Cause(ctx)
		return ctx.Err()
	})
	h.start()
	id := h.enqueue(q, 0)
	<-started
	if err := h.runner.Cancel(context.Background(), id); err != nil {
		t.Fatal(err)
	}
	if got := <-cause; !errors.Is(got, ErrCancelled) {
		t.Fatalf("cause %v", got)
	}
	h.waitState(id, rivertype.JobStateCancelled)
}

func TestWaitingListsQueuedJobs(t *testing.T) {
	h := newHarness(t)
	q := h.register(Spec{}, func(context.Context, Job, payload) error { return nil })
	a, b := h.enqueue(q, 1), h.enqueue(q, 2) // runner not started: both wait
	got, err := q.Waiting(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].ID != a || got[1].ID != b || got[1].Payload.N != 2 || got[0].Retry {
		t.Fatalf("waiting %+v", got)
	}
}

func TestCancelFinishedJob(t *testing.T) {
	h := newHarness(t)
	q := h.register(Spec{}, func(context.Context, Job, payload) error { return nil })
	h.start()
	id := h.enqueue(q, 0)
	h.waitState(id, rivertype.JobStateCompleted)
	if err := h.runner.Cancel(context.Background(), id); !errors.Is(err, ErrNotFound) {
		t.Fatalf("cancelling a done job: %v", err)
	}
}

func TestShutdownRequeuesWithoutUsingAnAttempt(t *testing.T) {
	h := newHarness(t)
	started := make(chan struct{})
	q := h.register(Spec{}, func(ctx context.Context, _ Job, _ payload) error {
		close(started)
		<-ctx.Done()
		return ctx.Err()
	})
	h.start()

	id := h.enqueue(q, 0)
	<-started
	h.shutdown()
	if j := h.waitState(id, rivertype.JobStateAvailable); j.Attempt != 0 {
		t.Fatalf("attempt %d", j.Attempt)
	}
}

// A job left "running" by a crash is requeued at startup, and the attempt still counts.
func TestRescueAfterCrash(t *testing.T) {
	h := newHarness(t)
	ran := make(chan int, 1)
	h.register(Spec{MaxAttempts: 3}, func(_ context.Context, job Job, _ payload) error { ran <- job.Attempt(); return nil })
	client, err := h.runner.riverClient()
	if err != nil {
		t.Fatal(err)
	}
	res, err := client.Insert(context.Background(), args{kind: "test", Payload: []byte(`{}`)},
		&river.InsertOpts{Queue: "test", ScheduledAt: time.Now().Add(time.Hour)})
	if err != nil {
		t.Fatal(err)
	}
	// Simulate the crash: the row says running, attempt 1, but nothing is running it.
	if _, err := h.store.RiverDB().Exec(`UPDATE river_job SET state = 'running', attempt = 1,
		attempted_at = datetime('now', '-1 minute') WHERE id = ?`, res.Job.ID); err != nil {
		t.Fatal(err)
	}

	h.start()
	if a := <-ran; a != 2 {
		t.Fatalf("rescued job ran as attempt %d, want 2", a)
	}
	j := h.waitState(res.Job.ID, rivertype.JobStateCompleted)
	if len(j.Errors) == 0 || j.Errors[0].Error != "interrupted: TellyFin stopped while this job was running" {
		t.Fatalf("errors %+v", j.Errors)
	}
}
