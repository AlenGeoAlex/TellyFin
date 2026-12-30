package jobs

import (
	"context"
	"testing"
	"time"
)

func TestRegisterMistakesPanic(t *testing.T) {
	h := newHarness(t)
	h.register(Spec{Kind: "alpha"}, nil)
	for name, fn := range map[string]func(){
		"duplicate": func() { h.register(Spec{Kind: "alpha"}, nil) },
		"bad kind":  func() { h.register(Spec{Kind: "Has Space"}, nil) },
		"after start": func() {
			if _, err := h.runner.riverClient(); err != nil {
				t.Fatal(err)
			}
			h.register(Spec{Kind: "beta"}, nil)
		},
	} {
		func() {
			defer func() {
				if recover() == nil {
					t.Errorf("%s: no panic", name)
				}
			}()
			fn()
		}()
	}
}

func TestRunWithoutHandlersWaitsForShutdown(t *testing.T) {
	h := newHarness(t)
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	if err := h.runner.Run(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestBackoffGrowsAndCaps(t *testing.T) {
	for attempt, want := range map[int]time.Duration{1: 30 * time.Second, 2: time.Minute, 4: 4 * time.Minute, 20: time.Hour} {
		d := exponentialBackoff(attempt)
		if d < want*8/10 || d > want*12/10 {
			t.Errorf("attempt %d: %s, want about %s", attempt, d, want)
		}
	}
}
