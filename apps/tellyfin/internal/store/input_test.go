package store

import (
	"context"
	"testing"
)

func TestAskAnswerClear(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()

	if err := s.AskInput(ctx, 7, "which show is this?"); err != nil {
		t.Fatal(err)
	}
	if qs := must(s.OpenQuestions(ctx))(t); len(qs) != 1 || qs[0].JobID != 7 || qs[0].Text != "which show is this?" {
		t.Fatalf("open questions: %+v", qs)
	}
	if _, ok, err := s.InputAnswer(ctx, 7); ok || err != nil {
		t.Fatalf("no answer yet: ok=%v err=%v", ok, err)
	}

	if err := s.AnswerInput(ctx, 7, []byte(`{"tmdb":42}`)); err != nil {
		t.Fatal(err)
	}
	if ans, ok, err := s.InputAnswer(ctx, 7); !ok || err != nil || string(ans) != `{"tmdb":42}` {
		t.Fatalf("answer: %s ok=%v err=%v", ans, ok, err)
	}
	if qs := must(s.OpenQuestions(ctx))(t); len(qs) != 0 {
		t.Fatalf("answered question still open: %+v", qs)
	}

	// Asking again (the answer did not help) clears the old answer.
	if err := s.AskInput(ctx, 7, "which episode?"); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.InputAnswer(ctx, 7); ok {
		t.Fatal("a new question should clear the old answer")
	}

	if err := s.ClearInput(ctx, 7); err != nil {
		t.Fatal(err)
	}
	if qs := must(s.OpenQuestions(ctx))(t); len(qs) != 0 {
		t.Fatalf("cleared question still open: %+v", qs)
	}
}

func TestAnswerWithoutQuestion(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	if err := s.AnswerInput(ctx, 9, []byte(`{}`)); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.InputAnswer(ctx, 9); !ok {
		t.Fatal("answer for a job that never asked should still be stored")
	}
}
