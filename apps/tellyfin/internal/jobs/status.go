package jobs

import (
	"cmp"
	"context"
	"slices"
	"sync"
	"sync/atomic"
	"time"
)

// Status is a running job as /status shows it.
type Status struct {
	ID      int64
	Kind    string
	Attempt int
	Message string
	Started time.Time
	Updated time.Time
}

// execution is one running attempt; it is the Job a handler sees.
type execution struct {
	cancel       context.CancelCauseFunc
	maxAttempts  int
	lastProgress atomic.Int64 // unix nanoseconds

	mu     sync.Mutex
	status Status
}

func (e *execution) ID() int64        { return e.status.ID }
func (e *execution) Attempt() int     { return e.status.Attempt }
func (e *execution) MaxAttempts() int { return e.maxAttempts }

func (e *execution) Progress(message string) {
	now := time.Now()
	e.lastProgress.Store(now.UnixNano())
	e.mu.Lock()
	e.status.Message = message
	e.status.Updated = now
	e.mu.Unlock()
}

func (e *execution) snapshot() Status {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.status
}

// track records a starting attempt so Running can show it.
func (r *Runner) track(id int64, kind string, attempt, maxAttempts int, cancel context.CancelCauseFunc) *execution {
	now := time.Now()
	e := &execution{cancel: cancel, maxAttempts: maxAttempts, status: Status{ID: id, Kind: kind, Attempt: attempt, Started: now, Updated: now}}
	e.lastProgress.Store(now.UnixNano())
	r.mu.Lock()
	r.running[id] = e
	r.mu.Unlock()
	return e
}

func (r *Runner) untrack(id int64) {
	r.mu.Lock()
	delete(r.running, id)
	r.mu.Unlock()
}

// Running returns the jobs running now, oldest first.
func (r *Runner) Running() []Status {
	r.mu.Lock()
	out := make([]Status, 0, len(r.running))
	for _, e := range r.running {
		out = append(out, e.snapshot())
	}
	r.mu.Unlock()
	slices.SortFunc(out, func(a, b Status) int { return cmp.Compare(a.ID, b.ID) })
	return out
}
