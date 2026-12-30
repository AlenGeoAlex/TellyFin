package download

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/archive"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/chat"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/fetch"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/jdownloader"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/jobs"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
)

// Container is a DLC job's payload: a DLC file to open. Opening it queues a download for
// each file it holds; the DLC job itself downloads nothing else.
type Container struct {
	Name       string         `json:"name"`
	Source     media.Location `json:"source"` // the .dlc file: a Telegram message or a URL
	StatusChat chat.Chat      `json:"status_chat,omitzero"`
	ReplyTo    int            `json:"reply_to"` // the message it came in; the files' statuses reply to it too
	Status     int            `json:"status"`
	Hints      Hints          `json:"hints,omitzero"` // passed to its files: a password, the episodes to take
}

// DLCOpener turns a DLC file into the files it holds: JDownloader, in practice.
type DLCOpener interface {
	Dir() string // where to write the DLC file to open
	Open(ctx context.Context, file string, tick func()) ([]jdownloader.File, error)
}

// UseDLC turns DLC files and links on. Call it before Register; without it they are
// answered with how to turn them on.
func (d *Downloads) UseDLC(o DLCOpener) { d.dlc = o }

// queueContainer queues a DLC job, replying to its message with the job's status.
func (d *Downloads) queueContainer(ctx context.Context, c Container, dedupe string) error {
	if d.dlc == nil {
		_, err := d.send.Send(ctx, c.StatusChat, "DLC files need JDownloader: set JDOWNLOADER_URL.", c.ReplyTo)
		return err
	}
	statusID, err := d.send.Send(ctx, c.StatusChat, fmt.Sprintf("📦 %s\nqueued", c.Name), c.ReplyTo)
	if err != nil {
		d.log.Warn("status message failed; opening without one", "err", err)
	}
	c.Status = statusID
	id, created, err := d.opens.Enqueue(ctx, c, jobs.EnqueueOptions{DedupeKey: dedupe})
	if err != nil {
		return err
	}
	text := fmt.Sprintf("📦 %s\nqueued · job %d · /cancel %d", c.Name, id, id)
	if !created {
		text = fmt.Sprintf("📦 %s\nalready queued as job %d", c.Name, id)
	}
	if statusID != 0 {
		_ = d.send.Edit(ctx, c.StatusChat, statusID, text)
	}
	return nil
}

// containers runs DLC jobs.
type containers struct{ d *Downloads }

func (containers) Spec() jobs.Spec {
	return jobs.Spec{
		Kind:        "dlc",
		Concurrency: 1, // JDownloader's link grabber is shared; one container at a time keeps it simple
		MaxAttempts: 3,
		// Opening polls JDownloader every few seconds and reports each poll.
		StallTimeout: 2 * time.Minute,
	}
}

func (c containers) Handle(ctx context.Context, job jobs.Job, ct Container) error {
	d := c.d
	edit := func(text string) {
		if ct.Status != 0 {
			_ = d.send.Edit(ctx, ct.StatusChat, ct.Status, fmt.Sprintf("%s\njob %d", text, job.ID()))
		}
	}
	fail := func(err error) error {
		last := job.Attempt() >= job.MaxAttempts() || jobs.IsPermanent(err)
		if last {
			edit(fmt.Sprintf("❌ %s\n%v", ct.Name, err))
		} else {
			edit(fmt.Sprintf("⚠️ %s\n%v\nretrying (attempt %d of %d)", ct.Name, err, job.Attempt(), job.MaxAttempts()))
		}
		return err
	}
	if d.dlc == nil {
		return fail(jobs.Permanent(fmt.Errorf("JDownloader is not set up (JDOWNLOADER_URL)")))
	}
	f := d.fetcherFor(ct.Source)
	if f == nil {
		return fail(jobs.Permanent(fmt.Errorf("no way to download %s", where(ct.Source))))
	}

	edit(fmt.Sprintf("🔓 %s\nopening", ct.Name))
	if err := os.MkdirAll(d.dlc.Dir(), 0o755); err != nil {
		return fail(err)
	}
	file := filepath.Join(d.dlc.Dir(), fmt.Sprintf("tellyfin-%d.dlc", job.ID()))
	defer os.Remove(file)
	_ = os.Remove(file) // a DLC is small: no resuming, an earlier attempt's file is not trusted
	if _, err := f.Fetch(ctx, ct.Source, file, func(fetch.Progress) { job.Progress("fetching " + ct.Name) }); err != nil {
		if fetch.Skip(err) {
			err = jobs.Permanent(err)
		}
		return fail(err)
	}
	files, err := d.dlc.Open(ctx, file, func() { job.Progress("opening " + ct.Name) })
	if err != nil {
		return fail(err)
	}
	if len(files) == 0 {
		return fail(jobs.Permanent(fmt.Errorf("no file in it is online")))
	}
	files, parts, left := d.pickFiles(ctx, files, ct.Hints)
	if len(files) == 0 {
		return fail(jobs.Permanent(fmt.Errorf("none of its %d files is an episode you asked for (%s)", left, ct.Hints)))
	}

	summary := containerSummary(ct.Name, files)
	if left > 0 {
		summary += fmt.Sprintf("\n%d more left out: not the episodes you asked for (%s)", left, ct.Hints)
	}
	edit(summary)
	for _, file := range files {
		req := Request{Name: file.Name, Size: file.Size, Locations: hostLocations(file.Mirrors), StatusChat: ct.StatusChat,
			Hints: ct.Hints, Parts: parts[file.Name]}
		// The same file from another DLC (a repost, a second mirror list) joins the queued job.
		if err := d.enqueue(ctx, req, ct.ReplyTo, fmt.Sprintf("file:%s:%d", file.Name, file.Size)); err != nil {
			return err // River retries; files already queued are deduped then
		}
	}
	return nil
}

// pickFiles keeps the DLC's files the hints ask for and finds its split archives. Archive
// parts are all kept: which episodes to take out of them is the extract job's choice. parts
// maps each part's name to its whole set's names, so the last part to arrive starts the
// extraction; left counts the files left out.
func (d *Downloads) pickFiles(ctx context.Context, files []jdownloader.File, h Hints) (keep []jdownloader.File, parts map[string][]string, left int) {
	parts = map[string][]string{}
	sets := map[string][]string{}
	for _, f := range files {
		if p, ok := archive.PartOf(f.Name); ok {
			sets[p.Set] = append(sets[p.Set], f.Name)
			keep = append(keep, f)
			continue
		}
		if d.wantsEpisode(ctx, f.Name, h) {
			keep = append(keep, f)
		} else {
			left++
		}
	}
	for _, names := range sets {
		for _, n := range names {
			parts[n] = names
		}
	}
	return keep, parts, left
}

// containerSummary is "📦 Show.zip: 2 files" and a line per file with its hosts.
func containerSummary(name string, files []jdownloader.File) string {
	var b strings.Builder
	fmt.Fprintf(&b, "📦 %s: %d file", name, len(files))
	if len(files) != 1 {
		b.WriteString("s")
	}
	for _, f := range files {
		hosts := make([]string, len(f.Mirrors))
		for i, m := range f.Mirrors {
			hosts[i] = m.Host
		}
		fmt.Fprintf(&b, "\n• %s (%s) · %s", f.Name, Size(f.Size), strings.Join(hosts, ", "))
	}
	return b.String()
}

// hostLocations makes a download's locations of a file's mirrors.
func hostLocations(mirrors []jdownloader.GrabbedLink) []media.Location {
	out := make([]media.Location, len(mirrors))
	for i, m := range mirrors {
		out[i] = media.Location{Type: media.LocationHost, Host: strings.TrimPrefix(strings.ToLower(m.Host), "www."), URL: m.URL}
	}
	return out
}
