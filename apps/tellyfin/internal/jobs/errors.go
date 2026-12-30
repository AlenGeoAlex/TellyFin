package jobs

import (
	"errors"
	"math/rand/v2"
	"time"
)

// ErrCancelled is the cause of a running job's context after Runner.Cancel, so a handler
// can tell "you cancelled it" from a failure: errors.Is(context.Cause(ctx), ErrCancelled).
var ErrCancelled = errors.New("cancelled")

// ErrNotFound means the job does not exist, or is not in a state the operation applies to.
var ErrNotFound = errors.New("job not found")

var (
	errTimeout = errors.New("timed out")
	errStalled = errors.New("stalled: no progress")
)

// Permanent wraps an error that retrying cannot fix (e.g. a deleted message).
// The job is cancelled at once instead of retried.
func Permanent(err error) error { return &permanentError{err} }

type permanentError struct{ err error }

func (e *permanentError) Error() string { return e.err.Error() }
func (e *permanentError) Unwrap() error { return e.err }

func IsPermanent(err error) bool {
	var p *permanentError
	return errors.As(err, &p)
}

// NeedsInput wraps a question only you can answer. The job is parked until you answer
// with Queue.Answer, then runs again with your answer as its payload.
func NeedsInput(err error) error { return &needsInputError{err} }

type needsInputError struct{ err error }

func (e *needsInputError) Error() string { return e.err.Error() }
func (e *needsInputError) Unwrap() error { return e.err }

func IsNeedsInput(err error) bool {
	var n *needsInputError
	return errors.As(err, &n)
}

// RetryAfter asks for the job to run again after d, such as a Telegram FLOOD_WAIT.
// It does not use up an attempt (it is a River snooze), so waiting out rate limits never
// makes a job give up. The error is logged but not stored in the job's history.
func RetryAfter(err error, d time.Duration) error { return &retryAfterError{err, max(d, 0)} }

type retryAfterError struct {
	err   error
	after time.Duration
}

func (e *retryAfterError) Error() string { return e.err.Error() }
func (e *retryAfterError) Unwrap() error { return e.err }

// exponentialBackoff waits 30s, 1m, 2m, ... up to an hour, with ±20% jitter so
// jobs that failed together (a host outage) do not all retry at the same moment.
func exponentialBackoff(attempt int) time.Duration {
	d := 30 * time.Second << min(max(attempt-1, 0), 7)
	d = min(d, time.Hour)
	return time.Duration(float64(d) * (0.8 + 0.4*rand.Float64()))
}
