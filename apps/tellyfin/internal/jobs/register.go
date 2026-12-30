package jobs

import (
	"encoding/json"
	"regexp"

	"github.com/riverqueue/river"
)

// args is the River job args type for every kind. River learns a worker's kind by calling
// Kind() on an args value, and river.AddWorkerArgs lets us pass one with the kind already
// filled in. So one Go type serves every kind registered at runtime, and the payload stays
// raw JSON until the worker decodes it into the handler's own type.
type args struct {
	kind    string
	Payload json.RawMessage `json:"payload"`
	// Dedupe is the only field River's unique check looks at (ByArgs with this tag).
	Dedupe string `json:"dedupe,omitempty" river:"unique"`
}

func (a args) Kind() string { return a.kind }

// kindName keeps kinds valid as both River kinds and River queue names (at least 2 characters).
var kindName = regexp.MustCompile(`^[a-z][a-z0-9_]+$`)

// Register adds a handler and returns the typed queue for its jobs. It panics on wiring
// mistakes (a bad or duplicate kind, or registering after the runner started), so they
// fail at startup.
func Register[P any](r *Runner, h Handler[P]) *Queue[P] {
	spec := h.Spec()
	switch {
	case r.built.Load():
		panic("jobs: Register after the runner started")
	case !kindName.MatchString(spec.Kind):
		panic("jobs: kind must be lower_snake_case, got " + spec.Kind)
	}
	if _, dup := r.kinds[spec.Kind]; dup {
		panic("jobs: kind registered twice: " + spec.Kind)
	}
	spec.Concurrency = max(spec.Concurrency, 1)
	if spec.MaxAttempts <= 0 {
		spec.MaxAttempts = 5
	}
	if spec.Backoff == nil {
		spec.Backoff = exponentialBackoff
	}

	river.AddWorkerArgs(r.workers, args{kind: spec.Kind}, &worker[P]{r: r, spec: spec, h: h})
	r.kinds[spec.Kind] = spec
	return &Queue[P]{r: r, spec: spec}
}
