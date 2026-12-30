package download

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/gotd/td/tgerr"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/chat"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/fetch"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/jobs"
)

// editEvery is how often the status message is edited while downloading. Edits are
// API calls on your account, so they are kept few.
const editEvery = 5 * time.Second

// status keeps one download's status message current, and its /status line.
type status struct {
	send chat.Messenger
	log  *slog.Logger
	req  Request
	job  jobs.Job

	via       string    // the fetcher in use
	started   time.Time // of this attempt's transfer
	fromBytes int64     // where this attempt started (a resumed file is not counted as speed)
	lastEdit  time.Time
	last      fetch.Progress
}

func newStatus(send chat.Messenger, log *slog.Logger, req Request, job jobs.Job) *status {
	return &status{send: send, log: log, req: req, job: job}
}

func (s *status) start(ctx context.Context, via string) {
	s.via, s.started, s.fromBytes, s.lastEdit = via, time.Now(), -1, time.Time{}
	s.job.Progress(fmt.Sprintf("%s: starting", s.req.Name))
	s.edit(ctx, fmt.Sprintf("⬇️ %s\nstarting from %s…\n%s", s.req.Name, via, s.footer()))
}

func (s *status) progress(ctx context.Context, p fetch.Progress) {
	if s.fromBytes < 0 {
		s.fromBytes = p.Downloaded
	}
	moved := p.Downloaded != s.last.Downloaded || p.Downloaded == 0
	s.last = p
	line := s.line()
	if moved { // the job's stall timer: fetchers report on a clock, so only bytes count, or the wait before the first
		s.job.Progress(s.req.Name + ": " + line)
	}
	if time.Since(s.lastEdit) >= editEvery {
		s.edit(ctx, fmt.Sprintf("⬇️ %s\n%s\n%s", s.req.Name, line, s.footer()))
	}
}

// line is "42% · 1.2 of 2.9 GB · 8.1 MB/s · 3 min left".
func (s *status) line() string {
	p := s.last
	total := p.Total
	if total == 0 {
		total = s.req.Size
	}
	parts := []string{}
	if total > 0 {
		parts = append(parts, fmt.Sprintf("%d%%", p.Downloaded*100/total),
			fmt.Sprintf("%s of %s", Size(p.Downloaded), Size(total)))
	} else {
		parts = append(parts, Size(p.Downloaded))
	}
	if speed := s.speed(); speed > 0 {
		parts = append(parts, Size(int64(speed))+"/s")
		if total > p.Downloaded {
			parts = append(parts, Duration(time.Duration(float64(total-p.Downloaded)/speed*float64(time.Second)))+" left")
		}
	}
	return strings.Join(parts, " · ")
}

// speed is bytes per second over this attempt so far.
func (s *status) speed() float64 {
	secs := time.Since(s.started).Seconds()
	if secs < 1 || s.fromBytes < 0 {
		return 0
	}
	return float64(s.last.Downloaded-s.fromBytes) / secs
}

// done reports the finished file; filing says the library's file job takes it from here.
func (s *status) done(ctx context.Context, path string, filing bool) {
	took := time.Since(s.started)
	size := s.last.Downloaded
	if st, err := os.Stat(path); err == nil {
		size = st.Size()
	}
	next := "Saved as " + filepath.Base(path)
	if filing {
		next = "Filing it into the library…"
	}
	s.edit(ctx, fmt.Sprintf("✅ %s\n%s in %s from %s\n%s", s.req.Name, Size(size), Duration(took), s.via, next))
}

func (s *status) failed(ctx context.Context, err error, final bool) {
	if final {
		s.edit(ctx, fmt.Sprintf("❌ %s\nGave up: %v", s.req.Name, err))
		return
	}
	s.edit(ctx, fmt.Sprintf("⚠️ %s\nAttempt %d of %d failed: %v\nIt will be tried again, continuing where it stopped.\n%s",
		s.req.Name, s.job.Attempt(), s.job.MaxAttempts(), err, s.footer()))
}

func (s *status) waiting(ctx context.Context, wait time.Duration) {
	s.edit(ctx, fmt.Sprintf("⏸ %s\nTelegram asked to wait %s; it continues after that.\n%s",
		s.req.Name, Duration(wait), s.footer()))
}

func (s *status) cancelled(ctx context.Context) {
	s.edit(ctx, fmt.Sprintf("⏹ %s\nCancelled.", s.req.Name))
}

func (s *status) footer() string {
	return fmt.Sprintf("job %d · /cancel %d", s.job.ID(), s.job.ID())
}

// edit replaces the status message. A failed edit is logged, never fatal: the download
// matters more than its status. It uses its own short deadline, so the final edit is sent
// even after the job's context was cancelled.
func (s *status) edit(ctx context.Context, text string) {
	if s.req.Status == 0 {
		return
	}
	s.lastEdit = time.Now()
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	if err := s.send.Edit(ctx, s.req.StatusChat, s.req.Status, text); err != nil && !tgerr.Is(err, "MESSAGE_NOT_MODIFIED") {
		s.log.Warn("status edit failed", "job", s.job.ID(), "err", err)
	}
}

// Size is "1.9 GB", "640 MB", "12 KB".
func Size(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%d MB", n>>20)
	}
	return fmt.Sprintf("%d KB", n>>10)
}

// Duration is "40 s", "3 min", "1 h 5 min".
func Duration(d time.Duration) string {
	switch {
	case d < time.Minute:
		return fmt.Sprintf("%d s", max(int(d.Seconds()), 1))
	case d < time.Hour:
		return fmt.Sprintf("%d min", int(d.Minutes()+0.5))
	}
	return fmt.Sprintf("%d h %d min", int(d.Hours()), int(d.Minutes())%60)
}
