package jobs

import (
	"context"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/riverqueue/river/rivertype"
)

func TestTimeout(t *testing.T) {
	h := newHarness(t)
	q := h.register(Spec{MaxAttempts: 1, Timeout: 50 * time.Millisecond}, func(ctx context.Context, _ Job, _ payload) error {
		<-ctx.Done()
		return ctx.Err()
	})
	h.start()
	if j := h.waitState(h.enqueue(q, 0), rivertype.JobStateDiscarded); !strings.HasPrefix(lastErr(j), "timed out") {
		t.Fatalf("error %q", lastErr(j))
	}
}

func TestStallCancelsOnlySilentJobs(t *testing.T) {
	h := newHarness(t)
	const stall = 80 * time.Millisecond
	q := h.register(Spec{MaxAttempts: 1, Concurrency: 2, StallTimeout: stall}, func(ctx context.Context, job Job, p payload) error {
		if p.N == 0 { // silent: should be cancelled
			<-ctx.Done()
			return ctx.Err()
		}
		for range 12 { // reports progress for three stall windows, then succeeds
			job.Progress("downloading")
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(stall / 4):
			}
		}
		return nil
	})
	h.start()

	silent, busy := h.enqueue(q, 0), h.enqueue(q, 1)
	if j := h.waitState(silent, rivertype.JobStateDiscarded); !strings.HasPrefix(lastErr(j), "stalled") {
		t.Fatalf("error %q", lastErr(j))
	}
	h.waitState(busy, rivertype.JobStateCompleted)
}

func TestConcurrencyLimitAndStatus(t *testing.T) {
	h := newHarness(t)
	var now, peak atomic.Int32
	release := make(chan struct{})
	q := h.register(Spec{Concurrency: 3}, func(_ context.Context, job Job, _ payload) error {
		n := now.Add(1)
		defer now.Add(-1)
		for p := peak.Load(); n > p && !peak.CompareAndSwap(p, n); p = peak.Load() {
		}
		job.Progress("working")
		<-release
		return nil
	})
	h.start()

	ids := make([]int64, 6)
	for i := range ids {
		ids[i] = h.enqueue(q, i)
	}
	deadline := time.Now().Add(5 * time.Second)
	for {
		st := h.runner.Running()
		if len(st) == 3 && st[0].Message == "working" && st[0].Kind == "test" {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("running: %+v", st)
		}
		time.Sleep(5 * time.Millisecond)
	}

	close(release)
	var wg sync.WaitGroup
	for _, id := range ids {
		wg.Go(func() { h.waitState(id, rivertype.JobStateCompleted) })
	}
	wg.Wait()
	if p := peak.Load(); p != 3 {
		t.Fatalf("peak concurrency %d, want 3", p)
	}
	if st := h.runner.Running(); len(st) != 0 {
		t.Fatalf("still running: %+v", st)
	}
}
