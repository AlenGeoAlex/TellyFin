// Package jobs runs durable background work: downloads, DLC unpacking, identification, backfills.
//
// It is a thin layer over River (riverqueue.com) with the SQLite driver. River stores the jobs,
// claims them, retries them and keeps their history. This package adds what TellyFin needs on
// top: a typed Handler per kind, stall detection driven by progress, live status, and parking a
// job until you answer. Handlers only see this package, never River.
package jobs

import (
	"context"
	"time"
)

// Spec configures one kind of job.
type Spec struct {
	// Kind names the work, such as "download". It is also the River queue name.
	Kind string
	// Concurrency is how many jobs of this kind run at once; 0 means 1.
	Concurrency int
	// MaxAttempts is how often a job is tried before it is discarded; 0 means 5.
	MaxAttempts int
	// Timeout bounds one attempt; 0 means none.
	Timeout time.Duration
	// StallTimeout cancels an attempt that reports no progress for this long; 0 disables it.
	StallTimeout time.Duration
	// Backoff is the wait before retrying after the given failed attempt (1, 2, ...).
	// Nil means exponential from 30 seconds, capped at an hour.
	Backoff func(attempt int) time.Duration
}

// Handler does the work of one job. It is generic over the job's payload type,
// so each handler gets its own typed payload instead of raw bytes.
type Handler[P any] interface {
	Spec() Spec
	Handle(ctx context.Context, job Job, payload P) error
}

// Job is what a handler sees of the job it runs.
type Job interface {
	ID() int64
	Attempt() int
	// MaxAttempts is the last attempt; a failure then is final.
	MaxAttempts() int
	// Progress records a status line (shown by /status) and resets the stall timer.
	Progress(message string)
}
