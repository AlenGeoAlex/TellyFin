package download

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/chat"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/config"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/fetch"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/jobs"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/library"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/store"
)

// fakeFetcher serves locations by message id: content to write, or an error.
type fakeFetcher struct {
	files map[int]string
	errs  map[int]error
	calls []int
}

func (f *fakeFetcher) Name() string                     { return "fake" }
func (f *fakeFetcher) CanFetch(loc media.Location) bool { return loc.Type == media.LocationTelegram }
func (f *fakeFetcher) Fetch(_ context.Context, loc media.Location, dest string, progress fetch.ProgressFunc) (fetch.Result, error) {
	f.calls = append(f.calls, loc.MessageID)
	if err := f.errs[loc.MessageID]; err != nil {
		return fetch.Result{}, err
	}
	body := f.files[loc.MessageID]
	progress(fetch.Progress{Downloaded: int64(len(body)) / 2, Total: int64(len(body))})
	return fetch.Result{Name: "from-host.mkv"}, os.WriteFile(dest, []byte(body), 0o600)
}

type fakeJob struct{ id, attempt, max int }

func (j fakeJob) ID() int64        { return int64(j.id) }
func (j fakeJob) Attempt() int     { return j.attempt }
func (j fakeJob) MaxAttempts() int { return j.max }
func (j fakeJob) Progress(string)  {}

// edits records what was posted and the last edit, with the chat they went to.
type edits struct {
	mu    sync.Mutex
	sent  []string
	last  string
	where chat.Chat
}

func (e *edits) Send(_ context.Context, to chat.Chat, text string, _ int) (int, error) {
	e.mu.Lock()
	defer e.mu.Unlock()
	e.sent = append(e.sent, text)
	e.where = to
	return len(e.sent), nil
}
func (e *edits) Edit(_ context.Context, in chat.Chat, _ int, text string) error {
	e.mu.Lock()
	e.last, e.where = text, in
	e.mu.Unlock()
	return nil
}

func setup(t *testing.T, f *fakeFetcher) (*Downloads, *edits, string) {
	t.Helper()
	db, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	dir := t.TempDir()
	e := &edits{}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	d := New(config.Download{Dir: dir, Concurrency: 1, HostPriority: []string{"telegram", "pixeldrain.com"}}, db, e, nil, log, f)
	d.Register(jobs.NewRunner(db, log, jobs.Options{})) // not started: jobs only queue
	return d, e, dir
}

func req(name string, msgs ...int) Request {
	r := Request{Name: name, Size: 4, Status: 9}
	for _, m := range msgs {
		r.Locations = append(r.Locations, media.Location{Type: media.LocationTelegram, ChatID: 1, MessageID: m})
	}
	return r
}

func TestDownloadSkipsGoneLocations(t *testing.T) {
	f := &fakeFetcher{files: map[int]string{2: "data"}, errs: map[int]error{1: fetch.ErrGone}}
	d, e, dir := setup(t, f)
	if err := d.Handle(context.Background(), fakeJob{1, 1, 5}, req("Silo S02E04.mkv", 1, 2)); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(filepath.Join(dir, "Silo S02E04.mkv")); string(got) != "data" {
		t.Fatalf("file %q", got)
	}
	if !strings.HasPrefix(e.last, "✅ Silo S02E04.mkv") {
		t.Fatalf("status %q", e.last)
	}
	// A second copy gets its own name instead of replacing the first.
	if err := d.Handle(context.Background(), fakeJob{2, 1, 5}, req("Silo S02E04.mkv", 2)); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "Silo S02E04 (2).mkv")); err != nil {
		t.Fatal(err)
	}
}

func TestDownloadAllGoneIsPermanent(t *testing.T) {
	f := &fakeFetcher{errs: map[int]error{1: fetch.ErrGone, 2: fetch.ErrGone}}
	d, e, _ := setup(t, f)
	err := d.Handle(context.Background(), fakeJob{1, 1, 5}, req("x.mkv", 1, 2))
	if !jobs.IsPermanent(err) || !strings.HasPrefix(e.last, "❌") {
		t.Fatalf("err %v, status %q", err, e.last)
	}
}

// A failure keeps the partial file for the next attempt; the last attempt removes it.
func TestDownloadFailureKeepsPartUntilLastAttempt(t *testing.T) {
	boom := errors.New("connection reset")
	f := &fakeFetcher{errs: map[int]error{1: boom}}
	d, e, _ := setup(t, f)
	part := d.partPath(3, req("x.mkv", 1).Locations[0])
	if err := os.WriteFile(part, []byte("ha"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := d.Handle(context.Background(), fakeJob{3, 1, 5}, req("x.mkv", 1)); !errors.Is(err, boom) {
		t.Fatal(err)
	}
	if _, err := os.Stat(part); err != nil || !strings.Contains(e.last, "Attempt 1 of 5") {
		t.Fatalf("part kept: %v, status %q", err, e.last)
	}
	_ = d.Handle(context.Background(), fakeJob{3, 5, 5}, req("x.mkv", 1))
	if _, err := os.Stat(part); !errors.Is(err, os.ErrNotExist) || !strings.HasPrefix(e.last, "❌") {
		t.Fatalf("part after last attempt: %v, status %q", err, e.last)
	}
}

func TestDownloadCancelled(t *testing.T) {
	f := &fakeFetcher{errs: map[int]error{1: context.Canceled}}
	d, e, _ := setup(t, f)
	ctx, cancel := context.WithCancelCause(context.Background())
	cancel(jobs.ErrCancelled)
	_ = d.Handle(ctx, fakeJob{4, 1, 5}, req("x.mkv", 1))
	if !strings.HasPrefix(e.last, "⏹") {
		t.Fatalf("status %q", e.last)
	}
}

func TestSafeName(t *testing.T) {
	for in, want := range map[string]string{
		"../../etc/passwd": "_.._etc_passwd",
		"a:b?.mkv":         "a_b_.mkv",
		"  .hidden.mkv ":   "hidden.mkv",
		"":                 "download",
	} {
		if got := safeName(in); got != want {
			t.Errorf("%q: got %q, want %q", in, got, want)
		}
	}
}

func TestStatusText(t *testing.T) {
	now := time.Now()
	got := statusText(
		[]jobs.Status{{ID: 5, Kind: "download", Attempt: 1, Message: "Silo.mkv: 42% · 1.2 of 2.9 GB"}, {ID: 6, Kind: "index_backfill"}},
		[]jobs.Waiting[Request]{{ID: 7, Payload: Request{Name: "Dune.mkv", Size: 3 << 30}, Retry: true, At: now.Add(2 * time.Minute)}},
		now)
	want := "📊 Downloads\n⬇️ Silo.mkv: 42% · 1.2 of 2.9 GB\n    job 5 · attempt 1\n⏳ Dune.mkv (3.0 GB)\n    job 7 · retrying in 2 min"
	if got != want {
		t.Fatalf("got\n%s\nwant\n%s", got, want)
	}
	if got := statusText(nil, nil, now); got != "📊 No downloads running or queued." {
		t.Fatal(got)
	}
}

// The same file dropped twice, here in two channels, is one job; the status goes to the
// channel it was posted in.
func TestDropInDedupesByDocument(t *testing.T) {
	d, e, _ := setup(t, &fakeFetcher{})
	ctx := context.Background()
	friends := chat.Chat{ChannelID: 42, AccessHash: 7}
	d.drops.set(42, 7, true)
	if where, ok := d.DropChannel(42); !ok || where != friends {
		t.Fatalf("drop channel %v %v", where, ok)
	}
	if _, ok := d.DropChannel(43); ok {
		t.Fatal("43 is not a drop channel")
	}

	file := DroppedFile{Chat: friends, ChatID: 42, MessageID: 1, Name: "Dune.mkv", Size: 1 << 30, DocumentID: 555}
	if err := d.DropIn(ctx, file); err != nil {
		t.Fatal(err)
	}
	if e.where != friends || !strings.Contains(e.last, "queued · job") {
		t.Fatalf("first drop: %q in %v", e.last, e.where)
	}
	file.ChatID, file.MessageID, file.Chat = 43, 9, chat.Chat{ChannelID: 43}
	if err := d.DropIn(ctx, file); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(e.last, "already queued as job") {
		t.Fatalf("second drop: %q", e.last)
	}
	waiting, err := d.queue.Waiting(ctx, 10)
	if err != nil || len(waiting) != 1 || waiting[0].Payload.StatusChat != friends {
		t.Fatalf("waiting %+v %v", waiting, err)
	}
}

// A mirror that fails for a reason a retry might fix does not stop the next one.
func TestDownloadFallsThroughFailingMirror(t *testing.T) {
	f := &fakeFetcher{files: map[int]string{2: "data"}, errs: map[int]error{1: errors.New("502 bad gateway")}}
	d, _, dir := setup(t, f)
	r := req("", 1, 2) // no name: the host's name for the file is used
	if err := d.Handle(context.Background(), fakeJob{1, 1, 5}, r); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "from-host.mkv")); err != nil {
		t.Fatal(err)
	}
	if parts, _ := filepath.Glob(filepath.Join(dir, ".tellyfin-*")); len(parts) != 0 {
		t.Fatalf("partial files left: %v", parts)
	}
}

func TestOrderedByHostPriority(t *testing.T) {
	d, _, _ := setup(t, &fakeFetcher{})
	got := d.ordered([]media.Location{
		{Type: media.LocationURL, URL: "https://cdn.example.com/a.mkv"},
		{Type: media.LocationHost, Host: "pixeldrain.com", URL: "https://pixeldrain.com/u/x"},
		{Type: media.LocationTelegram, MessageID: 5},
	})
	if got[0].Type != media.LocationTelegram || got[1].Host != "pixeldrain.com" || got[2].Type != media.LocationURL {
		t.Fatalf("order %+v", got)
	}
}

// hostFetcher claims one host, like Pixeldrain does.
type hostFetcher struct{ fakeFetcher }

func (*hostFetcher) CanFetch(loc media.Location) bool {
	return loc.Type == media.LocationHost && loc.Host == "pixeldrain.com"
}

func TestLinks(t *testing.T) {
	d, _, _ := setup(t, &fakeFetcher{})
	d.fetchers = append(d.fetchers, &hostFetcher{})
	got := d.Links(`Dune https://pixeldrain.com/u/abc123, mirror (https://cdn.example.com/Dune.2021.mkv).
		imdb https://www.imdb.com/title/tt1160419/ again https://pixeldrain.com/u/abc123`)
	if len(got) != 2 || got[0].Type != media.LocationHost || got[0].URL != "https://pixeldrain.com/u/abc123" ||
		got[1].Type != media.LocationURL || got[1].URL != "https://cdn.example.com/Dune.2021.mkv" {
		t.Fatalf("links %+v", got)
	}
}

type fakeFiler struct{ got []library.Request }

func (f *fakeFiler) Queue(_ context.Context, r library.Request) (int64, error) {
	f.got = append(f.got, r)
	return 1, nil
}

// A finished video goes to the library's file job, with what identification needs; other
// files stay in DOWNLOAD_DIR.
func TestFinishedVideoIsFiled(t *testing.T) {
	f := &fakeFetcher{files: map[int]string{1: "data"}}
	d, e, dir := setup(t, f)
	filer := &fakeFiler{}
	d.UseLibrary(filer)
	r := req("Silo S02E04.mkv", 1)
	r.Caption = "Silo S02E04 https://www.themoviedb.org/tv/125988"
	r.Hints = ParseHints(r.Caption)
	if err := d.Handle(context.Background(), fakeJob{1, 1, 5}, r); err != nil {
		t.Fatal(err)
	}
	want := library.Request{Path: filepath.Join(dir, "Silo S02E04.mkv"), Name: "Silo S02E04.mkv", Caption: r.Caption,
		IDs: media.IDs{TMDB: 125988}, Kind: media.KindSeries, Status: 9}
	if len(filer.got) != 1 || !reflect.DeepEqual(filer.got[0], want) {
		t.Fatalf("queued %+v", filer.got)
	}
	if !strings.Contains(e.last, "Filing it into the library") {
		t.Fatalf("status %q", e.last)
	}
	if err := d.Handle(context.Background(), fakeJob{2, 1, 5}, req("Silo S02E04.en.srt", 1)); err != nil {
		t.Fatal(err)
	}
	if len(filer.got) != 1 {
		t.Fatalf("a subtitle was filed: %+v", filer.got)
	}
}

type fakeGrouper struct {
	tagged, queued, untagged []int
}

func (g *fakeGrouper) Tag(_ context.Context, messageID int, _ string) (library.GroupRef, string, bool, error) {
	g.tagged = append(g.tagged, messageID)
	return library.GroupRef{ID: 1, N: len(g.tagged)}, "📎 Dark (2017) · group file", true, nil
}
func (g *fakeGrouper) Queued(_ context.Context, ref library.GroupRef, _ int64, _ int) error {
	g.queued = append(g.queued, ref.N)
	return nil
}
func (g *fakeGrouper) Untag(_ context.Context, ref library.GroupRef) error {
	g.untagged = append(g.untagged, ref.N)
	return nil
}

// Videos you send to Saved Messages join the open group; the same file sent twice is one
// group file; drop channels and archives are never tagged.
func TestDropInJoinsTheGroup(t *testing.T) {
	d, e, _ := setup(t, &fakeFetcher{})
	g := &fakeGrouper{}
	d.UseGroups(g)
	ctx := context.Background()
	file := DroppedFile{Chat: chat.SavedMessages, MessageID: 1, Name: "Dark.S01E03.mkv", Size: 1 << 20, DocumentID: 555}
	if err := d.DropIn(ctx, file); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(e.last, "group file") {
		t.Fatalf("status %q", e.last)
	}
	file.MessageID = 2
	_ = d.DropIn(ctx, file) // the same document again
	file = DroppedFile{Chat: chat.SavedMessages, MessageID: 3, Name: "Dark.S01.rar", DocumentID: 556}
	_ = d.DropIn(ctx, file)
	file = DroppedFile{Chat: chat.Chat{ChannelID: 42}, ChatID: 42, MessageID: 4, Name: "Dark.S01E04.mkv", DocumentID: 557}
	_ = d.DropIn(ctx, file)
	if !reflect.DeepEqual(g.tagged, []int{1, 2}) || !reflect.DeepEqual(g.queued, []int{1}) || !reflect.DeepEqual(g.untagged, []int{2}) {
		t.Fatalf("tagged %v, queued %v, untagged %v", g.tagged, g.queued, g.untagged)
	}
	w, _ := d.queue.Waiting(ctx, 10)
	if len(w) != 3 || w[0].Payload.Group != (library.GroupRef{ID: 1, N: 1}) {
		t.Fatalf("%+v", w)
	}
}
