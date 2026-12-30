package jobs

import (
	"context"
	"io"
	"log/slog"
	"path/filepath"
	"testing"
	"time"

	"github.com/riverqueue/river/rivertype"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/store"
)

type payload struct {
	N int `json:"n"`
}

// handler adapts a function to Handler for tests.
type handler struct {
	spec Spec
	fn   func(ctx context.Context, job Job, p payload) error
}

func (h handler) Spec() Spec { return h.spec }
func (h handler) Handle(ctx context.Context, job Job, p payload) error {
	return h.fn(ctx, job, p)
}

func noBackoff(int) time.Duration { return 0 }

type harness struct {
	t      *testing.T
	store  *store.Store
	runner *Runner
	stop   context.CancelFunc
	done   chan struct{}
}

func newHarness(t *testing.T) *harness {
	t.Helper()
	s, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "jobs.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = s.Close() })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	return &harness{t: t, store: s, runner: NewRunner(s, log, Options{PollInterval: 20 * time.Millisecond})}
}

func (h *harness) register(spec Spec, fn func(context.Context, Job, payload) error) *Queue[payload] {
	if spec.Kind == "" {
		spec.Kind = "test"
	}
	if spec.Backoff == nil {
		spec.Backoff = noBackoff
	}
	return Register[payload](h.runner, handler{spec, fn})
}

func (h *harness) start() {
	ctx, stop := context.WithCancel(context.Background())
	h.stop, h.done = stop, make(chan struct{})
	go func() {
		defer close(h.done)
		if err := h.runner.Run(ctx); err != nil {
			h.t.Error(err)
		}
	}()
	h.t.Cleanup(h.shutdown)
}

func (h *harness) shutdown() {
	h.stop()
	select {
	case <-h.done:
	case <-time.After(40 * time.Second):
		h.t.Fatal("runner did not stop")
	}
}

func (h *harness) enqueue(q *Queue[payload], n int) int64 {
	h.t.Helper()
	id, _, err := q.Enqueue(context.Background(), payload{N: n}, EnqueueOptions{})
	if err != nil {
		h.t.Fatal(err)
	}
	return id
}

// waitState waits for the job to reach state and returns it.
func (h *harness) waitState(id int64, state rivertype.JobState) *rivertype.JobRow {
	h.t.Helper()
	client, err := h.runner.riverClient()
	if err != nil {
		h.t.Fatal(err)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		j, err := client.JobGet(context.Background(), id)
		if err != nil {
			h.t.Fatal(err)
		}
		if j.State == state {
			return j
		}
		if time.Now().After(deadline) {
			h.t.Fatalf("job %d is %s, want %s (last error %q)", id, j.State, state, lastErr(j))
		}
		time.Sleep(5 * time.Millisecond)
	}
}

func lastErr(j *rivertype.JobRow) string {
	if len(j.Errors) == 0 {
		return ""
	}
	return j.Errors[len(j.Errors)-1].Error
}
