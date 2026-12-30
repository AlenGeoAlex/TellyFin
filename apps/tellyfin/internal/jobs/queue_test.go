package jobs

import (
	"context"
	"encoding/json"
	"testing"

	"github.com/riverqueue/river/rivertype"
)

func TestDedupeOnlyBlocksUnfinishedJobs(t *testing.T) {
	h := newHarness(t)
	release := make(chan struct{})
	q := h.register(Spec{}, func(context.Context, Job, payload) error { <-release; return nil })
	ctx := context.Background()
	opts := EnqueueOptions{DedupeKey: "chat:1:msg:2"}

	first, created, err := q.Enqueue(ctx, payload{N: 1}, opts)
	if err != nil || !created {
		t.Fatalf("first: created=%v err=%v", created, err)
	}
	dup, created, err := q.Enqueue(ctx, payload{N: 2}, opts) // a different payload, same key
	if err != nil || created || dup != first {
		t.Fatalf("duplicate should return the existing job: %d created=%v err=%v", dup, created, err)
	}

	h.start()
	close(release)
	h.waitState(first, rivertype.JobStateCompleted)
	again, created, err := q.Enqueue(ctx, payload{N: 1}, opts)
	if err != nil || !created || again == first {
		t.Fatalf("a finished job should not block the same work again: created=%v err=%v", created, err)
	}

	for range 2 { // jobs without a key never collide
		if _, created, err := q.Enqueue(ctx, payload{}, EnqueueOptions{}); err != nil || !created {
			t.Fatalf("keyless job: created=%v err=%v", created, err)
		}
	}
}

func TestParentAndPriority(t *testing.T) {
	h := newHarness(t)
	q := h.register(Spec{}, func(context.Context, Job, payload) error { return nil })
	id, _, err := q.Enqueue(context.Background(), payload{}, EnqueueOptions{ParentID: 12, Priority: 5})
	if err != nil {
		t.Fatal(err)
	}
	client, _ := h.runner.riverClient()
	j, err := client.JobGet(context.Background(), id)
	if err != nil {
		t.Fatal(err)
	}
	var meta struct {
		ParentID int64 `json:"parent_id"`
	}
	if err := json.Unmarshal(j.Metadata, &meta); err != nil || meta.ParentID != 12 || j.Priority != 1 {
		t.Fatalf("metadata %s priority %d", j.Metadata, j.Priority)
	}
}
