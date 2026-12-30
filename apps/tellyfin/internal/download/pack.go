package download

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"hash/fnv"
	"os"
	"path"
	"path/filepath"
	"slices"
	"strings"
	"time"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/archive"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/chat"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/jobs"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/library"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/store"
)

// An archive arrives as one or more downloads, one per part. Each finished part is moved
// into the archive's pack folder, DOWNLOAD_DIR/.pack-<key>; the download that completes the
// set queues the extract job, which unpacks the wanted files into DOWNLOAD_DIR.

// Unpack is an extract job's payload.
type Unpack struct {
	Set        string    `json:"set"` // the archive's name without part numbering
	Key        string    `json:"key"` // its pack folder is .pack-<key>
	Hints      Hints     `json:"hints,omitzero"`
	StatusChat chat.Chat `json:"status_chat,omitzero"`
	ReplyTo    int       `json:"reply_to"`
	Status     int       `json:"status"` // 0 until the job has sent its status message
}

// packKey names an archive's pack folder. Parts of one archive dropped one by one in the
// same chat meet in the same folder.
func packKey(where chat.Chat, set string) string {
	h := fnv.New64a()
	fmt.Fprintf(h, "%d/%s", where.ChannelID, strings.ToLower(set))
	return fmt.Sprintf("%x", h.Sum64())
}

func (d *Downloads) packDir(key string) string { return filepath.Join(d.cfg.Dir, ".pack-"+key) }

// finishPart moves a downloaded archive (part) into its pack folder, and queues the
// extraction once every part is there.
func (d *Downloads) finishPart(ctx context.Context, st *status, job jobs.Job, req Request, loc media.Location, name string, part archive.Part) error {
	key := packKey(req.StatusChat, part.Set)
	dir := d.packDir(key)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	if err := os.Rename(d.partPath(job.ID(), loc), filepath.Join(dir, safeName(name))); err != nil {
		return jobs.Permanent(err)
	}
	d.removeParts(job.ID())
	if !packReady(dir, req.Parts) {
		st.edit(ctx, fmt.Sprintf("✅ %s\npart of %s; waiting for its other parts", name, part.Set))
		return nil
	}
	u := Unpack{Set: part.Set, Key: key, Hints: req.Hints, StatusChat: req.StatusChat, ReplyTo: req.Status}
	id, _, err := d.unpacks.Enqueue(ctx, u, jobs.EnqueueOptions{DedupeKey: "extract:" + key})
	if err != nil {
		return err
	}
	st.edit(ctx, fmt.Sprintf("✅ %s\n%s is complete; extracting it as job %d", name, part.Set, id))
	return nil
}

// packReady reports whether the pack folder holds the whole archive: every part named in
// parts when they are known (a DLC lists them), else whatever opens without a missing part.
func packReady(dir string, parts []string) bool {
	have := packFiles(dir)
	if len(parts) > 0 {
		return !slices.ContainsFunc(parts, func(p string) bool { return !slices.Contains(have, safeName(p)) })
	}
	first := archive.First(have)
	if p, _ := archive.PartOf(first); p.Index != 1 {
		return false // not even the first part is here
	}
	a, err := archive.Open(filepath.Join(dir, first), "")
	if err == nil {
		a.Close()
	}
	return !errors.Is(err, archive.ErrIncomplete)
}

// packFiles lists the archive parts in a pack folder.
func packFiles(dir string) []string {
	entries, _ := os.ReadDir(dir)
	var out []string
	for _, e := range entries {
		if _, ok := archive.PartOf(e.Name()); ok && !e.IsDir() {
			out = append(out, e.Name())
		}
	}
	return out
}

// unpacks runs extract jobs.
type unpacks struct{ d *Downloads }

func (unpacks) Spec() jobs.Spec {
	return jobs.Spec{Kind: "extract", Concurrency: 1, MaxAttempts: 3, StallTimeout: 5 * time.Minute}
}

// errLocked: no password tried opened the archive.
var errLocked = errors.New("locked")

func (x unpacks) Handle(ctx context.Context, job jobs.Job, u Unpack) error {
	d := x.d
	if u.Status == 0 {
		id, err := d.send.Send(ctx, u.StatusChat, fmt.Sprintf("📂 %s\nextracting · job %d", u.Set, job.ID()), u.ReplyTo)
		if err != nil {
			d.log.Warn("status message failed; extracting without one", "err", err)
		}
		u.Status = id
	}
	edit := func(text string) {
		if u.Status != 0 {
			_ = d.send.Edit(context.WithoutCancel(ctx), u.StatusChat, u.Status, text)
		}
	}
	files, err := d.unpack(ctx, job, u, edit)
	switch {
	case errors.Is(err, errLocked):
		if err := d.askPassword(ctx, u, edit); err != nil {
			return err
		}
		return nil // done for now: a reply with the password queues a new attempt
	case err != nil:
		last := job.Attempt() >= job.MaxAttempts() || jobs.IsPermanent(err)
		if last {
			edit(fmt.Sprintf("❌ %s\n%v\nThe parts stay in %s.", u.Set, err, d.packDir(u.Key)))
		} else {
			edit(fmt.Sprintf("⚠️ %s\n%v\nretrying (attempt %d of %d)", u.Set, err, job.Attempt(), job.MaxAttempts()))
		}
		return err
	}
	filing := false
	for _, f := range files { // each video is filed on its own; questions come as replies to this message
		filing = d.file(ctx, library.Request{Path: f, Name: filepath.Base(f), IDs: u.Hints.IDs, Kind: u.Hints.Kind,
			ReplyTo: u.Status, StatusChat: u.StatusChat}) || filing
	}
	var b strings.Builder
	fmt.Fprintf(&b, "✅ %s: %d file", u.Set, len(files))
	if len(files) != 1 {
		b.WriteString("s")
	}
	for _, f := range files {
		size := int64(0)
		if st, err := os.Stat(f); err == nil {
			size = st.Size()
		}
		fmt.Fprintf(&b, "\n• %s (%s)", filepath.Base(f), Size(size))
	}
	if filing {
		b.WriteString("\nFiling them into the library; anything it needs to ask comes as a reply here.")
	}
	edit(b.String())
	return nil
}

// unpack finds the password, extracts the wanted files into DOWNLOAD_DIR and removes the
// pack folder. It returns errLocked if no password it knows opens the archive.
func (d *Downloads) unpack(ctx context.Context, job jobs.Job, u Unpack, edit func(string)) ([]string, error) {
	dir := d.packDir(u.Key)
	parts := packFiles(dir)
	if len(parts) == 0 {
		return nil, jobs.Permanent(fmt.Errorf("its parts are gone from %s", dir))
	}
	first := filepath.Join(dir, archive.First(parts))

	password, err := d.findPassword(ctx, first, u.Hints.Password)
	if err != nil {
		return nil, err
	}
	a, err := archive.Open(first, password)
	if err != nil {
		return nil, err
	}
	defer a.Close()

	var total int64
	var skipped []string
	keep := map[string]bool{}
	for _, e := range a.Entries() {
		if d.wanted(ctx, e.Name, u.Hints) {
			keep[e.Name] = true
			total += e.Size
		} else {
			skipped = append(skipped, path.Base(e.Name))
		}
	}
	if len(keep) == 0 {
		return nil, jobs.Permanent(fmt.Errorf("nothing in it to keep (%s)", strings.Join(skipped, ", ")))
	}

	out := filepath.Join(dir, ".out")
	if err := os.MkdirAll(out, 0o755); err != nil {
		return nil, err
	}
	var lastEdit time.Time
	extracted, err := archive.Extract(ctx, a, out, func(e archive.Entry) bool { return keep[e.Name] }, func(done int64) {
		job.Progress(fmt.Sprintf("extracting %s: %s of %s", u.Set, Size(done), Size(total)))
		if time.Since(lastEdit) >= editEvery {
			lastEdit = time.Now()
			edit(fmt.Sprintf("📂 %s\nextracting · %s of %s\njob %d", u.Set, Size(done), Size(total), job.ID()))
		}
	})
	if err != nil {
		_ = os.RemoveAll(out) // a retry extracts again from the parts
		return nil, err
	}
	var placed []string
	for _, f := range extracted {
		p, err := place(f, d.cfg.Dir, filepath.Base(f))
		if err != nil {
			return placed, err
		}
		placed = append(placed, p)
	}
	if password != "" {
		_ = d.store.RememberPassword(ctx, password)
	}
	_ = os.RemoveAll(dir)
	return placed, nil
}

// knownPasswords is how many remembered passwords are tried on a locked archive.
const knownPasswords = 10

// findPassword returns the password that opens the archive: the one given, none, or one that
// worked before, in that order.
func (d *Downloads) findPassword(ctx context.Context, first, given string) (string, error) {
	tries := []string{given, ""}
	known, err := d.store.Passwords(ctx, knownPasswords)
	if err != nil {
		return "", err
	}
	tries = append(tries, known...)
	tried := map[string]bool{}
	for _, pw := range tries {
		if tried[pw] {
			continue
		}
		tried[pw] = true
		err := archive.Check(ctx, first, pw)
		switch {
		case err == nil:
			return pw, nil
		case errors.Is(err, archive.ErrPassword):
			continue
		case errors.Is(err, archive.ErrIncomplete):
			return "", jobs.Permanent(err)
		default:
			return "", err
		}
	}
	return "", errLocked
}

// wanted is whether to extract a file: videos and subtitles, not samples, and only the
// episodes the hints ask for.
func (d *Downloads) wanted(ctx context.Context, name string, h Hints) bool {
	base := strings.ToLower(path.Base(name))
	ext := path.Ext(base)
	if !slices.Contains(keepExts, ext) || strings.Contains(base, "sample") {
		return false
	}
	if len(h.Episodes) == 0 || slices.Contains(subtitleExts, ext) {
		return true // subtitles go with their episode by name; the library step matches them
	}
	return d.wantsEpisode(ctx, base, h)
}

var (
	subtitleExts = library.SubtitleExts
	keepExts     = append(slices.Clone(library.VideoExts), library.SubtitleExts...)
)

// wantsEpisode parses a file's name for its episode and asks the hints.
func (d *Downloads) wantsEpisode(ctx context.Context, name string, h Hints) bool {
	if d.parser == nil || len(h.Episodes) == 0 {
		return true
	}
	r, err := d.parser.Parse(ctx, name, "")
	if err != nil {
		d.log.Warn("could not parse a file name; keeping the file", "name", name, "err", err)
		return true
	}
	return h.Wants(r.Season, r.Episodes)
}

// askPassword edits the status message into a question and remembers it, so a reply to it
// with the password queues the extraction again.
func (d *Downloads) askPassword(ctx context.Context, u Unpack, edit func(string)) error {
	if u.Status == 0 {
		return jobs.Permanent(fmt.Errorf("%s is locked and there is no message to ask for its password", u.Set))
	}
	u.Hints.Password = ""
	payload, _ := json.Marshal(u)
	if err := d.store.Ask(ctx, u.StatusChat.ChannelID, u.Status, store.Prompt{Kind: "password", Payload: string(payload)}); err != nil {
		return err
	}
	edit(fmt.Sprintf("🔒 %s is locked, and no password I know opens it.\nReply to this message with its password.", u.Set))
	return nil
}

// Asks reports whether a question of this kind (an archive's password) is the download's to answer.
func Asks(kind string) bool { return kind == "password" }

// Answer takes your reply to a password question and queues the extraction again.
func (d *Downloads) Answer(ctx context.Context, p store.Prompt, text string) error {
	var u Unpack
	if err := json.Unmarshal([]byte(p.Payload), &u); err != nil {
		return err
	}
	u.Hints.Password = ParseHints(text).Password
	if u.Hints.Password == "" { // the reply is the password itself
		u.Hints.Password = strings.TrimSpace(text)
	}
	_ = d.send.Edit(ctx, u.StatusChat, u.Status, fmt.Sprintf("🔑 %s\ntrying the password", u.Set))
	// No dedupe: the job that asked may not have finished yet, and the answer must not be
	// folded into it. Extract jobs run one at a time, so two never unpack one folder at once.
	_, _, err := d.unpacks.Enqueue(ctx, u, jobs.EnqueueOptions{})
	return err
}
