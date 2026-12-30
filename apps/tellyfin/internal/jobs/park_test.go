package jobs

import (
	"context"
	"errors"
	"testing"

	"github.com/riverqueue/river/rivertype"
)

func TestNeedsInputThenAnswer(t *testing.T) {
	h := newHarness(t)
	q := h.register(Spec{}, func(_ context.Context, _ Job, p payload) error {
		if p.N == 0 {
			return NeedsInput(errors.New("which show is this?"))
		}
		return nil
	})
	h.start()
	ctx := context.Background()

	id := h.enqueue(q, 0)
	h.waitState(id, rivertype.JobStateCancelled)
	qs, err := h.store.OpenQuestions(ctx)
	if err != nil || len(qs) != 1 || qs[0].JobID != id || qs[0].Text != "which show is this?" {
		t.Fatalf("open questions %+v (%v)", qs, err)
	}

	if err := q.Answer(ctx, id, payload{N: 7}); err != nil {
		t.Fatal(err)
	}
	h.waitState(id, rivertype.JobStateCompleted)
	if qs, _ := h.store.OpenQuestions(ctx); len(qs) != 0 {
		t.Fatalf("question left behind: %+v", qs)
	}
	if _, ok, _ := h.store.InputAnswer(ctx, id); ok {
		t.Fatal("answer should be cleared once the job is done")
	}
}

func TestCancelDropsTheQuestion(t *testing.T) {
	h := newHarness(t)
	q := h.register(Spec{}, func(context.Context, Job, payload) error {
		return NeedsInput(errors.New("which episode?"))
	})
	h.start()
	ctx := context.Background()
	id := h.enqueue(q, 0)
	h.waitState(id, rivertype.JobStateCancelled)
	if err := h.runner.Cancel(ctx, id); err != nil {
		t.Fatal(err)
	}
	if qs, _ := h.store.OpenQuestions(ctx); len(qs) != 0 {
		t.Fatalf("cancelled job still asks: %+v", qs)
	}
}

func TestAnswerUnknownJob(t *testing.T) {
	h := newHarness(t)
	q := h.register(Spec{}, func(context.Context, Job, payload) error { return nil })
	if err := q.Answer(context.Background(), 999, payload{}); !errors.Is(err, ErrNotFound) {
		t.Fatalf("got %v", err)
	}
}
