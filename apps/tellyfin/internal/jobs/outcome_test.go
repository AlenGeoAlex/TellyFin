package jobs

import (
	"context"
	"errors"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/rivertype"
)

func TestTypedPayloadAndDone(t *testing.T) {
	h := newHarness(t)
	got := make(chan int, 1)
	q := h.register(Spec{}, func(_ context.Context, _ Job, p payload) error { got <- p.N; return nil })
	h.start()

	id := h.enqueue(q, 42)
	if n := <-got; n != 42 {
		t.Fatalf("payload %d", n)
	}
	h.waitState(id, rivertype.JobStateCompleted)
}

func TestRetriesThenSucceeds(t *testing.T) {
	h := newHarness(t)
	var calls atomic.Int32
	q := h.register(Spec{MaxAttempts: 3}, func(_ context.Context, job Job, _ payload) error {
		if calls.Add(1) < 3 {
			return errors.New("host busy")
		}
		if job.Attempt() != 3 {
			t.Errorf("attempt %d", job.Attempt())
		}
		return nil
	})
	h.start()
	h.waitState(h.enqueue(q, 0), rivertype.JobStateCompleted)
}

func TestDiscardedAfterMaxAttempts(t *testing.T) {
	h := newHarness(t)
	q := h.register(Spec{MaxAttempts: 2}, func(context.Context, Job, payload) error { return errors.New("nope") })
	h.start()
	if j := h.waitState(h.enqueue(q, 0), rivertype.JobStateDiscarded); j.Attempt != 2 {
		t.Fatalf("attempt %d", j.Attempt)
	}
}

func TestPermanentIsCancelledAtOnce(t *testing.T) {
	h := newHarness(t)
	q := h.register(Spec{MaxAttempts: 5}, func(context.Context, Job, payload) error {
		return Permanent(errors.New("message deleted"))
	})
	h.start()
	j := h.waitState(h.enqueue(q, 0), rivertype.JobStateCancelled)
	if j.Attempt != 1 || !strings.Contains(lastErr(j), "message deleted") {
		t.Fatalf("attempt %d, error %q", j.Attempt, lastErr(j))
	}
}

func TestBadPayloadIsCancelled(t *testing.T) {
	h := newHarness(t)
	h.register(Spec{}, func(context.Context, Job, payload) error { return nil })
	client, err := h.runner.riverClient()
	if err != nil {
		t.Fatal(err)
	}
	res, err := client.Insert(context.Background(), args{kind: "test", Payload: []byte(`{"n":"x"}`)}, &river.InsertOpts{Queue: "test"})
	if err != nil {
		t.Fatal(err)
	}
	h.start()
	if j := h.waitState(res.Job.ID, rivertype.JobStateCancelled); !strings.Contains(lastErr(j), "decode payload") {
		t.Fatalf("error %q", lastErr(j))
	}
}

func TestPanicIsAFailure(t *testing.T) {
	h := newHarness(t)
	q := h.register(Spec{MaxAttempts: 1}, func(_ context.Context, _ Job, p payload) error {
		if p.N == 1 {
			panic("boom")
		}
		return nil
	})
	h.start()
	if j := h.waitState(h.enqueue(q, 1), rivertype.JobStateDiscarded); !strings.Contains(lastErr(j), "boom") {
		t.Fatalf("error %q", lastErr(j))
	}
	h.waitState(h.enqueue(q, 2), rivertype.JobStateCompleted) // the worker survived
}

func TestRetryAfterDoesNotUseAnAttempt(t *testing.T) {
	h := newHarness(t)
	var calls atomic.Int32
	q := h.register(Spec{MaxAttempts: 1}, func(context.Context, Job, payload) error {
		if calls.Add(1) <= 2 {
			return RetryAfter(errors.New("FLOOD_WAIT_1"), 10*time.Millisecond)
		}
		return nil
	})
	h.start()
	// With MaxAttempts 1, two counted failures would discard it; snoozes do not count.
	h.waitState(h.enqueue(q, 0), rivertype.JobStateCompleted)
	if c := calls.Load(); c != 3 {
		t.Fatalf("calls %d", c)
	}
}
