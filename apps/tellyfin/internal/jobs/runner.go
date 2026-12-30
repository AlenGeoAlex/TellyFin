package jobs

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"log/slog"
	"sync"
	"sync/atomic"
	"time"

	"github.com/riverqueue/river"
	"github.com/riverqueue/river/riverdriver/riversqlite"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/store"
)

// Runner owns the River client. Register every handler, then call Run.
type Runner struct {
	store   *store.Store
	log     *slog.Logger
	poll    time.Duration
	driver  *riversqlite.Driver
	workers *river.Workers
	kinds   map[string]Spec

	once      sync.Once
	client    *river.Client[*sql.Tx]
	clientErr error
	built     atomic.Bool // set when the client is built; Register after that is a bug
	started   atomic.Bool
	stopping  atomic.Bool // set before River cancels running jobs, so they snooze instead of failing

	mu      sync.Mutex
	running map[int64]*execution
}

type Options struct {
	// PollInterval is how often River looks for due jobs; 0 means 1 second.
	// Jobs inserted by this process are picked up at once regardless.
	PollInterval time.Duration
}

func NewRunner(s *store.Store, log *slog.Logger, opts Options) *Runner {
	return &Runner{
		store:   s,
		log:     log.With("component", "jobs"),
		poll:    cmpOr(opts.PollInterval, time.Second),
		driver:  riversqlite.New(s.RiverDB()),
		workers: river.NewWorkers(),
		kinds:   map[string]Spec{},
		running: map[int64]*execution{},
	}
}

// riverClient builds the client on first use, after every handler is registered.
func (r *Runner) riverClient() (*river.Client[*sql.Tx], error) {
	r.once.Do(func() {
		r.built.Store(true)
		cfg := &river.Config{
			Logger:            r.log.With("component", "river"),
			FetchPollInterval: r.poll,
			FetchCooldown:     min(100*time.Millisecond, r.poll),
			// Timeouts are ours (Spec.Timeout), so River never cancels a long download on its own.
			JobTimeout: -1,
			// River's rescuer re-runs jobs "running" longer than this. Downloads can take hours,
			// so it is set far out; crashes are handled at startup by rescueInterrupted instead.
			RescueStuckJobsAfter: 7 * 24 * time.Hour,
			// Parked jobs are cancelled jobs; keep them long enough for you to answer.
			CancelledJobRetentionPeriod: 30 * 24 * time.Hour,
		}
		if len(r.kinds) > 0 {
			cfg.Workers = r.workers
			cfg.Queues = map[string]river.QueueConfig{}
			for kind, spec := range r.kinds {
				cfg.Queues[kind] = river.QueueConfig{MaxWorkers: spec.Concurrency}
			}
		}
		r.client, r.clientErr = river.NewClient(r.driver, cfg)
	})
	return r.client, r.clientErr
}

// Run works jobs until ctx is done, then cancels running jobs and waits up to 30 seconds
// for them to return. Interrupted jobs go back to the queue without using up an attempt.
func (r *Runner) Run(ctx context.Context) error {
	if !r.started.CompareAndSwap(false, true) {
		return errors.New("jobs: runner already started")
	}
	client, err := r.riverClient()
	if err != nil {
		return fmt.Errorf("river client: %w", err)
	}
	if len(r.kinds) == 0 {
		<-ctx.Done()
		return nil
	}
	if n, err := r.rescueInterrupted(ctx); err != nil {
		return fmt.Errorf("requeue interrupted jobs: %w", err)
	} else if n > 0 {
		r.log.Warn("requeued jobs interrupted by the last shutdown", "count", n)
	}

	// River gets its own context so we can mark the shutdown before it cancels any job.
	if err := client.Start(context.WithoutCancel(ctx)); err != nil {
		return fmt.Errorf("start river: %w", err)
	}
	<-ctx.Done()
	r.stopping.Store(true)
	stopCtx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if err := client.StopAndCancel(stopCtx); err != nil {
		return fmt.Errorf("stop river: %w", err)
	}
	return nil
}

func cmpOr(d, fallback time.Duration) time.Duration {
	if d > 0 {
		return d
	}
	return fallback
}
