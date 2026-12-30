// Package library runs the file job: it works out what a downloaded video is, moves it
// into the media library under the name Jellyfin expects, and asks Jellyfin to scan.
//
// A download only downloads; it queues a file job when it finishes, so filing can fail and
// be retried on its own (a full library disk never means downloading again). A file that
// cannot be identified, or that is already in the library, stays in DOWNLOAD_DIR and its
// status message asks you; your reply queues the job again with the answer.
package library

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/chat"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/identify"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/jobs"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/metadata"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/store"
)

// Request is a file job's payload.
type Request struct {
	Path    string     `json:"path"` // the downloaded file, in DOWNLOAD_DIR
	Name    string     `json:"name"` // its name as posted, which identification reads
	Caption string     `json:"caption,omitempty"`
	IDs     media.IDs  `json:"ids,omitzero"` // from a TMDB or IMDb link you gave
	Kind    media.Kind `json:"kind,omitempty"`
	// Status is the message to edit with the outcome, 0 for none: then success is quiet,
	// and a question or a failure is sent as a reply to ReplyTo.
	Status     int       `json:"status,omitempty"`
	ReplyTo    int       `json:"reply_to,omitempty"`
	StatusChat chat.Chat `json:"status_chat,omitzero"`
	// Decision is your answer when the title was already in the library.
	Decision Decision `json:"decision,omitempty"`
	// Group is the group the file was sent in (/group), if any; Confirmed says you
	// confirmed it belongs there although its name says otherwise.
	Group     GroupRef `json:"group,omitzero"`
	Confirmed bool     `json:"confirmed,omitempty"`
	// Choices are the titles offered when asking what the file is; a reply picks one by number.
	Choices []media.Title `json:"choices,omitempty"`
}

// Decision is what to do with a file whose title is already in the library.
type Decision string

const (
	Keep    Decision = "keep"    // file it next to the other copy, with its resolution in the name
	Replace Decision = "replace" // file it and delete the other copy
	Skip    Decision = "skip"    // delete the download
)

// Identifier says what a release is (the identify chain).
type Identifier interface {
	Identify(ctx context.Context, release media.Release, h identify.Hints) (media.Identified, error)
}

// Library files videos into Root.
type Library struct {
	root     string
	tmpl     Templates
	ident    Identifier
	store    *store.Store
	send     chat.Messenger
	jellyfin *Jellyfin
	log      *slog.Logger
	queue    *jobs.Queue[Request]
	runner   *jobs.Runner
	titles   metadata.Provider // nil without TMDB: groups are opened by name only
}

func New(root string, tmpl Templates, ident Identifier, db *store.Store, send chat.Messenger, jf *Jellyfin, log *slog.Logger) *Library {
	return &Library{root: root, tmpl: tmpl, ident: ident, store: db, send: send, jellyfin: jf,
		log: log.With("component", "library")}
}

// Register adds the file job to the runner.
func (l *Library) Register(r *jobs.Runner) {
	l.runner = r
	l.queue = jobs.Register[Request](r, files{l})
}

// UseTitles lets /group find shows on TMDB.
func (l *Library) UseTitles(p metadata.Provider) { l.titles = p }

// Queue queues filing a downloaded video. A file already queued is not queued twice.
func (l *Library) Queue(ctx context.Context, r Request) (int64, error) {
	id, _, err := l.queue.Enqueue(ctx, r, jobs.EnqueueOptions{DedupeKey: "file:" + r.Path})
	return id, err
}

type files struct{ l *Library }

func (files) Spec() jobs.Spec {
	// One at a time, so two episodes never both decide they are the first copy. Moves are
	// renames; the timeout is for a copy across disks.
	return jobs.Spec{Kind: "file", Concurrency: 1, MaxAttempts: 5, Timeout: 2 * time.Hour}
}

func (f files) Handle(ctx context.Context, job jobs.Job, r Request) error {
	l := f.l
	name := cmp.Or(r.Name, filepath.Base(r.Path))
	if _, err := os.Stat(r.Path); err != nil {
		if errors.Is(err, os.ErrNotExist) {
			l.say(ctx, &r, fmt.Sprintf("❌ %s\nIt is no longer in the downloads folder.", name))
			return jobs.Permanent(err)
		}
		return err
	}
	hints := identify.Hints{Caption: r.Caption, IDs: r.IDs, Kind: r.Kind}
	member, err := l.groupHints(ctx, r, &hints)
	if errors.Is(err, errLeftGroup) { // taken out with /undo while it was downloading
		removeWithSidecars(r.Path)
		return nil
	}
	if err != nil {
		return err
	}
	job.Progress("identifying " + name)
	release := media.Release{FileName: name, Caption: r.Caption}
	id, err := l.ident.Identify(ctx, release, hints)
	var unsure *identify.NeedsInputError
	if errors.As(err, &unsure) {
		return l.askWhat(ctx, r, name, unsure)
	}
	var mismatch *identify.MismatchError
	if errors.As(err, &mismatch) {
		return l.askMismatch(ctx, r, name, mismatch)
	}
	if err != nil {
		return l.failed(ctx, job, &r, name, err)
	}

	dst := resolve(l.root, l.tmpl.render(id, filepath.Ext(r.Path)))
	dups := slices.DeleteFunc(duplicates(dst, id, l.ownFolders()), func(p string) bool { return p == r.Path })
	if len(dups) > 0 && r.Decision == "" {
		if id.Title.IDs.TMDB != 0 { // the answer re-runs the job; don't search TMDB again
			r.IDs, r.Kind = id.Title.IDs, id.Title.Kind
		}
		return l.askDuplicate(ctx, r, id, dups)
	}
	if r.Decision == Skip {
		removeWithSidecars(r.Path)
		l.say(ctx, &r, fmt.Sprintf("⏭ %s\nSkipped: %s is already in the library. The download was deleted.", name, label(id)))
		return nil
	}

	job.Progress("filing " + name)
	final, err := l.place(r, id, dst, dups)
	if err != nil {
		return l.failed(ctx, job, &r, name, err)
	}
	l.jellyfin.Changed()
	l.log.Info("filed", "file", name, "as", final, "by", id.By)
	note := ""
	if member {
		if err := l.store.SetGroupFile(ctx, r.Group.ID, r.Group.N, "in", final); err != nil {
			l.log.Warn("group file not updated", "err", err)
		}
		note = fmt.Sprintf("\n📎 group file %d · reply /undo to take it out", r.Group.N)
	}
	if r.Status != 0 {
		rel, _ := filepath.Rel(l.root, final)
		l.say(ctx, &r, fmt.Sprintf("📚 %s\nis in the library: %s%s", label(id), rel, note))
	}
	return nil
}

// ownFolders is whether the movie template gives each movie its own folder (the
// directory part names the title), so any video in it is that movie.
func (l *Library) ownFolders() bool {
	return strings.Contains(filepath.Dir(l.tmpl.Movie), "{TITLE}") || strings.Contains(filepath.Dir(l.tmpl.Movie), "{ORIGINAL_TITLE}")
}

// place moves the video and its subtitles to dst; with Keep beside the copy already
// there, with Replace over it.
func (l *Library) place(r Request, id media.Identified, dst string, dups []string) (string, error) {
	if _, err := os.Lstat(dst); err == nil || r.Decision == Keep && len(dups) > 0 {
		if r.Decision != Replace {
			dst = versioned(dst, id.Release.Quality.Resolution)
		}
	}
	subs := sidecars(r.Path)
	if err := move(r.Path, dst); err != nil {
		return "", err
	}
	stem := strings.TrimSuffix(dst, filepath.Ext(dst))
	for sub, rest := range subs {
		if err := move(sub, stem+rest); err != nil {
			l.log.Warn("subtitle not moved", "file", sub, "err", err)
		}
	}
	if r.Decision == Replace {
		for _, old := range dups {
			if old != dst {
				removeWithSidecars(old)
			}
		}
	}
	return dst, nil
}

func removeWithSidecars(video string) {
	for sub := range sidecars(video) {
		_ = os.Remove(sub)
	}
	_ = os.Remove(video)
}

// failed reports an attempt that failed. Only the last one is reported: the file stays in
// the downloads folder.
func (l *Library) failed(ctx context.Context, job jobs.Job, r *Request, name string, err error) error {
	if job.Attempt() >= job.MaxAttempts() || jobs.IsPermanent(err) {
		l.say(ctx, r, fmt.Sprintf("❌ %s\nCould not file it: %v\nIt stays in the downloads folder.", name, err))
	}
	return err
}

// askWhat asks you what the file is; a reply with a TMDB or IMDb link files it.
func (l *Library) askWhat(ctx context.Context, r Request, name string, unsure *identify.NeedsInputError) error {
	var b strings.Builder
	fmt.Fprintf(&b, "❓ %s\nI can't tell what this is: %s.", name, unsure.Reason)
	b.WriteString(choiceList(unsure.Guess.Candidates))
	if len(unsure.Guess.Candidates) > 0 {
		b.WriteString("\nReply with a number, or with its TMDB or IMDb link. It waits in the downloads folder.")
	} else {
		b.WriteString("\nReply with its TMDB or IMDb link. It waits in the downloads folder.")
	}
	r.IDs, r.Kind, r.Choices = media.IDs{}, "", unsure.Guess.Candidates
	return l.ask(ctx, r, "identify", b.String())
}

// askMismatch asks about a file sent in a group whose name names another title.
func (l *Library) askMismatch(ctx context.Context, r Request, name string, m *identify.MismatchError) error {
	return l.ask(ctx, r, "mismatch", fmt.Sprintf("🤔 %s\nThis looks like %q, not %s, the group's show.\n"+
		"Reply add (it is %s), alone (identify it on its own) or skip (delete it).", name, m.Looks, titleLabel(m.Group), m.Group.Name))
}

// choiceList numbers titles for a reply to pick from.
func choiceList(ts []media.Title) string {
	var b strings.Builder
	for i, t := range ts {
		fmt.Fprintf(&b, "\n%d. %s: %s", i+1, titleLabel(t), tmdbURL(t))
	}
	return b.String()
}

// askDuplicate asks what to do with a title that is already in the library.
func (l *Library) askDuplicate(ctx context.Context, r Request, id media.Identified, dups []string) error {
	var b strings.Builder
	fmt.Fprintf(&b, "📚 %s is already in the library:", label(id))
	for _, d := range dups {
		rel, _ := filepath.Rel(l.root, d)
		size := ""
		if st, err := os.Stat(d); err == nil {
			size = fmt.Sprintf(" (%s)", sizeText(st.Size()))
		}
		fmt.Fprintf(&b, "\n• %s%s", rel, size)
	}
	if st, err := os.Stat(r.Path); err == nil {
		fmt.Fprintf(&b, "\nThis download: %s (%s)", cmp.Or(id.Release.Quality.Resolution, "resolution unknown"), sizeText(st.Size()))
	}
	b.WriteString("\nReply keep (keep both), replace (delete the old one) or skip (delete this download).")
	return l.ask(ctx, r, "duplicate", b.String())
}

// ask puts a question in the status message (or a reply, if there is none) and remembers
// it, so a reply to that message answers it.
func (l *Library) ask(ctx context.Context, r Request, kind, text string) error {
	l.say(ctx, &r, text)
	if r.Status == 0 {
		return jobs.Permanent(errors.New("no message to ask in"))
	}
	r.Decision = ""
	payload, _ := json.Marshal(r)
	return l.store.Ask(ctx, r.StatusChat.ChannelID, r.Status, store.Prompt{Kind: kind, Payload: string(payload)})
}

// Asks reports whether a question of this kind is the library's to answer.
func Asks(kind string) bool {
	return kind == "identify" || kind == "duplicate" || kind == "mismatch" || kind == "group"
}

// Answer takes your reply to one of the library's questions and queues the file again.
// A reply that does not answer it asks again.
func (l *Library) Answer(ctx context.Context, p store.Prompt, text string) error {
	if p.Kind == "group" {
		return l.answerGroup(ctx, p, text)
	}
	var r Request
	if err := json.Unmarshal([]byte(p.Payload), &r); err != nil {
		return err
	}
	name := cmp.Or(r.Name, filepath.Base(r.Path))
	again := func(hint string) error {
		_, _ = l.send.Send(ctx, r.StatusChat, hint, r.Status)
		return l.store.Ask(ctx, r.StatusChat.ChannelID, r.Status, p)
	}
	switch p.Kind {
	case "identify":
		t, ok := choose(text, r.Choices)
		if !ok {
			return again("Reply with one of the numbers, or a TMDB or IMDb link, like https://www.themoviedb.org/tv/1399")
		}
		r.IDs, r.Kind, r.Choices = t.IDs, t.Kind, nil
		l.say(ctx, &r, fmt.Sprintf("🔎 %s\nfiling it as %s", name, cmp.Or(titleLabel(t), "that link")))
	case "mismatch":
		switch d, _ := decision(text); {
		case d == Skip:
			_ = l.store.SetGroupFile(ctx, r.Group.ID, r.Group.N, "removed", "")
			removeWithSidecars(r.Path)
			l.say(ctx, &r, fmt.Sprintf("⏭ %s\nTaken out of the group and deleted.", name))
			return nil
		case strings.HasPrefix(strings.ToLower(strings.TrimSpace(text)), "add"):
			r.Confirmed = true
			l.say(ctx, &r, fmt.Sprintf("📎 %s\nadded to the group; filing it", name))
		case strings.HasPrefix(strings.ToLower(strings.TrimSpace(text)), "alone"):
			if err := l.store.SetGroupFile(ctx, r.Group.ID, r.Group.N, "alone", ""); err != nil {
				return err
			}
			l.say(ctx, &r, fmt.Sprintf("🔎 %s\nidentifying it on its own", name))
		default:
			return again("Reply add, alone or skip.")
		}
	case "duplicate":
		d, ok := decision(text)
		if !ok {
			return again("Reply keep, replace or skip.")
		}
		r.Decision = d
		l.say(ctx, &r, fmt.Sprintf("📚 %s\n%s: filing it", name, d))
	default:
		return fmt.Errorf("unknown question %q", p.Kind)
	}
	_, _, err := l.queue.Enqueue(ctx, r, EnqueueAgain)
	return err
}

// EnqueueAgain queues a file job without dedupe: the job that asked may not have finished
// yet, and the answer must not be folded into it.
var EnqueueAgain = jobs.EnqueueOptions{}

// choose reads a reply to "what is this": a number from choices, or a TMDB or IMDb link
// (returned as a title with only its ids and kind).
func choose(text string, choices []media.Title) (media.Title, bool) {
	if n, err := strconv.Atoi(strings.Trim(strings.TrimSpace(text), ".#")); err == nil {
		if n >= 1 && n <= len(choices) {
			return choices[n-1], true
		}
		return media.Title{}, false
	}
	ids, kind, ok := identify.ParseLink(text)
	return media.Title{IDs: ids, Kind: kind}, ok
}

func decision(text string) (Decision, bool) {
	words := strings.Fields(strings.ToLower(text))
	if len(words) == 0 {
		return "", false
	}
	switch strings.Trim(words[0], ".!") {
	case "keep", "both", "k":
		return Keep, true
	case "replace", "r":
		return Replace, true
	case "skip", "s", "no":
		return Skip, true
	}
	return "", false
}

// say edits the status message, or sends one as a reply when there is none yet.
func (l *Library) say(ctx context.Context, r *Request, text string) {
	ctx, cancel := context.WithTimeout(context.WithoutCancel(ctx), 15*time.Second)
	defer cancel()
	if r.Status != 0 {
		if err := l.send.Edit(ctx, r.StatusChat, r.Status, text); err != nil {
			l.log.Warn("status edit failed", "err", err)
		}
		return
	}
	id, err := l.send.Send(ctx, r.StatusChat, text, r.ReplyTo)
	if err != nil {
		l.log.Warn("status message failed", "err", err)
		return
	}
	r.Status = id
}

// label is "Dark (2017) S01E03" or "Aasai (1995)".
func label(id media.Identified) string {
	s := titleLabel(id.Title)
	if eps := id.Episodes; len(eps) > 0 {
		s += fmt.Sprintf(" S%02dE%02d", eps[0].Season, eps[0].Episode)
		if last := eps[len(eps)-1]; last.Episode != eps[0].Episode {
			s += fmt.Sprintf("-E%02d", last.Episode)
		}
	}
	return s
}

func titleLabel(t media.Title) string {
	if t.Year == 0 {
		return t.Name
	}
	return fmt.Sprintf("%s (%d)", t.Name, t.Year)
}

func tmdbURL(t media.Title) string {
	kind := "movie"
	if t.Kind == media.KindSeries {
		kind = "tv"
	}
	return fmt.Sprintf("https://www.themoviedb.org/%s/%d", kind, t.IDs.TMDB)
}

// sizeText is "1.9 GB" or "640 MB".
func sizeText(n int64) string {
	if n >= 1<<30 {
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	}
	return fmt.Sprintf("%d MB", n>>20)
}
