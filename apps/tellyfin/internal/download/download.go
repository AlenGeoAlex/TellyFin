// Package download runs the download job: it fetches a file from the first of its locations
// that still has it into DOWNLOAD_DIR, and keeps a status message up to date while it does.
//
// A job keeps a partial file per location (.tellyfin-<job>-<location>.part) between attempts, so a retry or a
// restart continues where it stopped. A finished video is handed to the library's file job,
// which names it and moves it into the library.
package download

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"hash/fnv"
	"log/slog"
	"net/url"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/gotd/td/tgerr"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/archive"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/chat"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/config"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/fetch"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/jobs"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/library"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/parse"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/store"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/telegram"
)

// Request is a download job's payload.
type Request struct {
	ReleaseID int64            `json:"release_id,omitempty"` // 0 for a file you dropped in
	Name      string           `json:"name"`
	Size      int64            `json:"size"`
	Locations []media.Location `json:"locations"` // tried in order
	Status    int              `json:"status"`    // the message edited with progress; 0 for none
	// StatusChat is where Status is: Saved Messages, or the drop channel the file was posted in.
	StatusChat chat.Chat `json:"status_chat,omitzero"`
	Hints      Hints     `json:"hints,omitzero"`
	// Caption is the post's text, which the file job reads when the name is cut short.
	Caption string `json:"caption,omitempty"`
	// Group is the group (/group) the video was sent in, if any.
	Group library.GroupRef `json:"group,omitzero"`
	// Parts are all the parts' names when this file is one part of a split archive and the
	// others are known (from a DLC); nil otherwise.
	Parts []string `json:"parts,omitempty"`
}

// NameParser reads a file name's season and episodes, to pick episodes out of a pack.
type NameParser interface {
	Parse(ctx context.Context, name, caption string) (parse.Result, error)
}

// Filer files a finished video into the library (the library's file job).
type Filer interface {
	Queue(ctx context.Context, r library.Request) (int64, error)
}

// Grouper numbers videos you send into the open group (/group).
type Grouper interface {
	Tag(ctx context.Context, messageID int, name string) (library.GroupRef, string, bool, error)
	Queued(ctx context.Context, ref library.GroupRef, jobID int64, statusID int) error
	Untag(ctx context.Context, ref library.GroupRef) error
}

// ChannelFinder looks a channel up on Telegram by @name, t.me link or id.
type ChannelFinder interface {
	LookupChannel(ctx context.Context, ref string) (telegram.Channel, error)
}

// Downloads queues and runs downloads.
type Downloads struct {
	cfg      config.Download
	store    *store.Store
	send     chat.Messenger
	find     ChannelFinder
	log      *slog.Logger
	fetchers []fetch.Fetcher
	runner   *jobs.Runner
	dlc      DLCOpener // nil without JDownloader
	opens    *jobs.Queue[Container]
	unpacks  *jobs.Queue[Unpack]
	parser   NameParser
	filer    Filer   // nil: finished files stay in DOWNLOAD_DIR
	groups   Grouper // nil: no groups
	queue    *jobs.Queue[Request]
	drops    dropChannels
}

func New(cfg config.Download, db *store.Store, send chat.Messenger, find ChannelFinder, log *slog.Logger, fetchers ...fetch.Fetcher) *Downloads {
	return &Downloads{cfg: cfg, store: db, send: send, find: find, log: log.With("component", "download"),
		fetchers: fetchers, drops: dropChannels{ids: map[int64]int64{}}}
}

// Register adds the download and DLC jobs to the runner.
func (d *Downloads) Register(r *jobs.Runner) {
	d.runner = r
	d.queue = jobs.Register[Request](r, d)
	d.opens = jobs.Register[Container](r, containers{d})
	d.unpacks = jobs.Register[Unpack](r, unpacks{d})
}

// UseLibrary hands every finished video to the library's file job.
func (d *Downloads) UseLibrary(f Filer) { d.filer = f }

// UseGroups tags videos you send while a group is open.
func (d *Downloads) UseGroups(g Grouper) { d.groups = g }

// UseParser lets episode hints pick files out of packs. Without one, every file is taken.
func (d *Downloads) UseParser(p NameParser) { d.parser = p }

func (d *Downloads) Spec() jobs.Spec {
	return jobs.Spec{
		Kind:        "download",
		Concurrency: d.cfg.Concurrency,
		MaxAttempts: 5,
		// No Timeout: a big file on a slow day may take hours. A stall is what ends an attempt.
		StallTimeout: 3 * time.Minute,
	}
}

// Handle tries the request's locations in host-priority order: the first that works wins.
//
//   - A location without the file, or one that cannot be downloaded unattended (a captcha),
//     is skipped; a dead Telegram post is remembered so it is never tried again.
//   - Any other failure (a host error, a dropped connection) also moves on to the next
//     location, keeping its partial file. If every location failed this way, the attempt
//     fails and is retried later, resuming each partial file.
//   - A cancel, stall or shutdown, or a Telegram flood wait, ends the attempt at once.
func (d *Downloads) Handle(ctx context.Context, job jobs.Job, req Request) error {
	st := newStatus(d.send, d.log, req, job)
	if err := os.MkdirAll(d.cfg.Dir, 0o755); err != nil {
		return err
	}
	var skipped, failed []error
	for _, loc := range d.ordered(req.Locations) {
		f := d.fetcherFor(loc)
		if f == nil {
			skipped = append(skipped, fmt.Errorf("no way to download %s", where(loc)))
			continue
		}
		st.start(ctx, f.Name())
		res, err := f.Fetch(ctx, loc, d.partPath(job.ID(), loc), func(p fetch.Progress) { st.progress(ctx, p) })
		if err == nil {
			return d.finish(ctx, st, job, req, loc, res)
		}
		if ctx.Err() != nil {
			return d.stopped(ctx, st, job, err)
		}
		if wait, ok := tgerr.AsFloodWait(err); ok {
			st.waiting(ctx, wait)
			return jobs.RetryAfter(err, wait)
		}
		err = fmt.Errorf("%s: %w", f.Name(), err)
		d.log.Warn("location failed, trying the next", "job", job.ID(), "location", where(loc), "err", err)
		if !fetch.Skip(err) {
			failed = append(failed, err)
			continue
		}
		skipped = append(skipped, err)
		if errors.Is(err, fetch.ErrGone) && loc.Type == media.LocationTelegram {
			_ = d.store.SourceGone(ctx, loc.ChatID, loc.MessageID)
		}
	}

	if len(failed) == 0 { // nothing left that a retry could fix
		err := fmt.Errorf("no location can deliver the file: %w", errors.Join(skipped...))
		d.removeParts(job.ID())
		st.failed(ctx, err, true)
		return jobs.Permanent(err)
	}
	err := errors.Join(failed...)
	last := job.Attempt() >= job.MaxAttempts()
	if last {
		d.removeParts(job.ID())
	}
	st.failed(ctx, err, last)
	return err
}

// finish moves the finished file to its name in DOWNLOAD_DIR and drops other partial files.
func (d *Downloads) finish(ctx context.Context, st *status, job jobs.Job, req Request, loc media.Location, res fetch.Result) error {
	name := req.Name
	if name == "" {
		name = res.Name
	}
	if part, ok := archive.PartOf(name); ok {
		return d.finishPart(ctx, st, job, req, loc, name, part)
	}
	final, err := place(d.partPath(job.ID(), loc), d.cfg.Dir, name)
	if err != nil {
		return jobs.Permanent(err)
	}
	d.removeParts(job.ID())
	if req.ReleaseID != 0 { // the index page then shows it as downloaded
		if err := d.store.MarkFetched(ctx, req.ReleaseID); err != nil {
			d.log.Warn("could not mark the file downloaded", "release", req.ReleaseID, "err", err)
		}
	}
	st.done(ctx, final, d.file(ctx, library.Request{Path: final, Name: name, Caption: req.Caption,
		IDs: req.Hints.IDs, Kind: req.Hints.Kind, Status: req.Status, StatusChat: req.StatusChat, Group: req.Group}))
	return nil
}

// file queues filing a finished video into the library, and reports whether it did.
// Anything else (a subtitle, an unknown type) stays in DOWNLOAD_DIR.
func (d *Downloads) file(ctx context.Context, r library.Request) bool {
	if d.filer == nil || !library.IsVideo(r.Path) {
		return false
	}
	if _, err := d.filer.Queue(context.WithoutCancel(ctx), r); err != nil {
		d.log.Error("could not queue filing; the file stays in the downloads folder", "file", r.Path, "err", err)
		return false
	}
	return true
}

// stopped reports an attempt ended by its context: cancelled by you (partial files are
// removed), or stalled, timed out or shut down (kept, to resume).
func (d *Downloads) stopped(ctx context.Context, st *status, job jobs.Job, err error) error {
	cause := context.Cause(ctx)
	if errors.Is(cause, jobs.ErrCancelled) {
		d.removeParts(job.ID())
		st.cancelled(ctx)
		return err
	}
	if cause != nil && !errors.Is(cause, context.Canceled) {
		err = cause // "stalled" or "timed out" says more than "context canceled"
	}
	st.failed(ctx, err, job.Attempt() >= job.MaxAttempts())
	return err
}

// ordered sorts locations by HOST_PRIORITY; unlisted hosts keep their order, last.
func (d *Downloads) ordered(locs []media.Location) []media.Location {
	rank := func(loc media.Location) int {
		if i := slices.Index(d.cfg.HostPriority, hostKey(loc)); i >= 0 {
			return i
		}
		return len(d.cfg.HostPriority)
	}
	out := slices.Clone(locs)
	slices.SortStableFunc(out, func(a, b media.Location) int { return cmp.Compare(rank(a), rank(b)) })
	return out
}

// hostKey is what HOST_PRIORITY names a location by: "telegram", or the host's domain.
func hostKey(loc media.Location) string {
	if loc.Type == media.LocationTelegram {
		return "telegram"
	}
	if u, err := url.Parse(loc.URL); err == nil && loc.Host == "" {
		return strings.TrimPrefix(strings.ToLower(u.Hostname()), "www.")
	}
	return loc.Host
}

// where names a location in logs and errors.
func where(loc media.Location) string {
	if loc.Type == media.LocationTelegram {
		return fmt.Sprintf("telegram message %d in %d", loc.MessageID, loc.ChatID)
	}
	return loc.URL
}

// partPath is a location's partial file. It is named after the location, not its place in
// the list, so a retry resumes the same mirror even if HOST_PRIORITY changed meanwhile, and
// two mirrors' bytes never mix.
func (d *Downloads) partPath(jobID int64, loc media.Location) string {
	h := fnv.New32a()
	fmt.Fprintf(h, "%s|%d|%d|%s", loc.Type, loc.ChatID, loc.MessageID, loc.URL)
	return filepath.Join(d.cfg.Dir, fmt.Sprintf(".tellyfin-%d-%08x.part", jobID, h.Sum32()))
}

func (d *Downloads) removeParts(jobID int64) {
	parts, _ := filepath.Glob(filepath.Join(d.cfg.Dir, fmt.Sprintf(".tellyfin-%d-*.part", jobID)))
	for _, p := range parts {
		_ = os.Remove(p)
	}
}

// fetcherFor returns the fetcher for loc: the first that can, with a fallback only if no
// other can.
func (d *Downloads) fetcherFor(loc media.Location) fetch.Fetcher {
	var fallback fetch.Fetcher
	for _, f := range d.fetchers {
		switch {
		case !f.CanFetch(loc):
		case !isFallback(f):
			return f
		case fallback == nil:
			fallback = f
		}
	}
	return fallback
}

func isFallback(f fetch.Fetcher) bool {
	_, ok := f.(fetch.Fallback)
	return ok
}

// place moves the finished part file to its own name in dir, adding " (2)", " (3)", ...
// rather than replacing a file that is already there.
func place(part, dir, name string) (string, error) {
	name = safeName(name)
	ext := filepath.Ext(name)
	base := strings.TrimSuffix(name, ext)
	for i := 1; ; i++ {
		path := filepath.Join(dir, name)
		if i > 1 {
			path = filepath.Join(dir, fmt.Sprintf("%s (%d)%s", base, i, ext))
		}
		if _, err := os.Lstat(path); errors.Is(err, os.ErrNotExist) {
			return path, os.Rename(part, path)
		}
	}
}

// safeName keeps a file name inside its folder and valid on common file systems.
func safeName(name string) string {
	name = strings.Map(func(r rune) rune {
		if strings.ContainsRune(`/\:*?"<>|`, r) || r < 32 {
			return '_'
		}
		return r
	}, strings.TrimSpace(name))
	name = strings.TrimLeft(name, ".")
	if name == "" {
		return "download"
	}
	return name
}
