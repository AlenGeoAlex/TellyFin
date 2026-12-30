package library

import (
	"context"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/chat"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/identify"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/jobs"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/store"
)

// The TypeScript bot's templates, which are also the defaults.
var tsTemplates = Templates{
	Movie:  "/movies/{LANGUAGE_NAME}/{TITLE} ({YEAR})/{TITLE} {YEAR}.{EXT}",
	Series: "/shows/{LANGUAGE_NAME}/{TITLE} ({YEAR})/Season {SEASON_PAD}/{TITLE} {SEASON_EPISODE}.{EXT}",
}

var (
	dark  = media.Title{Kind: media.KindSeries, Name: "Dark", Year: 2017, Language: "de", IDs: media.IDs{TMDB: 70523}}
	aasai = media.Title{Kind: media.KindMovie, Name: "Aasai", Year: 1995, Language: "ta"}
)

func episode(t media.Title, eps ...int) media.Identified {
	id := media.Identified{Title: t}
	for _, e := range eps {
		id.Episodes = append(id.Episodes, media.EpisodeNumber{Season: 1, Episode: e})
	}
	return id
}

func TestRender(t *testing.T) {
	jf := Templates{Movie: "Movies/{TITLE} ({YEAR}) [tmdbid-{TMDB_ID}]/{TITLE} ({YEAR}) - {RESOLUTION}.{EXT}", Series: tsTemplates.Series}
	noYear := aasai
	noYear.Year = 0
	slash := media.Title{Kind: media.KindMovie, Name: "Face/Off: Part 2?", Year: 1997}
	for _, c := range []struct {
		tmpl Templates
		id   media.Identified
		want string
	}{
		{tsTemplates, episode(dark, 3), "shows/German/Dark (2017)/Season 01/Dark S01E03.mkv"},
		{tsTemplates, episode(dark, 1, 2), "shows/German/Dark (2017)/Season 01/Dark S01E01-E02.mkv"},
		{tsTemplates, media.Identified{Title: aasai}, "movies/Tamil/Aasai (1995)/Aasai 1995.mkv"},
		{tsTemplates, media.Identified{Title: noYear}, "movies/Tamil/Aasai/Aasai.mkv"},
		{tsTemplates, media.Identified{Title: slash}, "movies/Unknown/FaceOff Part 2 (1997)/FaceOff Part 2 1997.mkv"},
		{jf, media.Identified{Title: aasai}, "Movies/Aasai (1995)/Aasai (1995).mkv"},
	} {
		if got := c.tmpl.render(c.id, ".MKV"); got != filepath.FromSlash(c.want) {
			t.Errorf("got %q, want %q", got, c.want)
		}
	}
	withNames := tsTemplates
	withNames.Languages = map[string]string{"ta": "tamil"} // the TypeScript bot's language.json
	if got := withNames.render(media.Identified{Title: aasai}, ".mkv"); got != filepath.FromSlash("movies/tamil/Aasai (1995)/Aasai 1995.mkv") {
		t.Errorf("with language.json: %q", got)
	}
	if !Inside("/media", "/media/.tellyfin/downloads") || Inside("/media", "/data/downloads") || Inside("/media", "/media2") {
		t.Error("Inside")
	}
	if err := tsTemplates.Check(); err != nil {
		t.Error(err)
	}
	if err := (Templates{Movie: "{TITLE}.{EXT}", Series: "{TITLE}/{SEASON}.{EXT}"}).Check(); err == nil {
		t.Error("a series template without the episode passed")
	}
	if err := (Templates{Movie: "{TITEL}.{EXT}", Series: tsTemplates.Series}).Check(); err == nil {
		t.Error("an unknown placeholder passed")
	}
}

func TestResolveReusesFolders(t *testing.T) {
	root := t.TempDir()
	for _, d := range []string{"shows/german/Dark (2017) [tmdbid-70523]", "movies/Tamil/Aasai", "movies/Tamil/Kadhal (2004)", "movies/Tamil/Kadhal (1990)"} {
		if err := os.MkdirAll(filepath.Join(root, d), 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for rel, want := range map[string]string{
		"shows/German/Dark (2017)/Season 01/Dark S01E03.mkv": "shows/german/Dark (2017) [tmdbid-70523]/Season 01/Dark S01E03.mkv",
		"movies/Tamil/Aasai (1995)/Aasai 1995.mkv":           "movies/Tamil/Aasai/Aasai 1995.mkv",          // the year-less folder
		"movies/Tamil/Kadhal/Kadhal.mkv":                     "movies/Tamil/Kadhal/Kadhal.mkv",             // two years: neither is it
		"movies/Tamil/Kadhal (2010)/Kadhal 2010.mkv":         "movies/Tamil/Kadhal (2010)/Kadhal 2010.mkv", // another film
	} {
		if got := resolve(root, filepath.FromSlash(rel)); got != filepath.Join(root, filepath.FromSlash(want)) {
			t.Errorf("%s: got %s", rel, got)
		}
	}
}

// --- the file job ---

type fakeIdentifier map[string]media.Identified

func (f fakeIdentifier) Identify(_ context.Context, r media.Release, h identify.Hints) (media.Identified, error) {
	if h.IDs.TMDB == 70523 {
		return episode(dark, 4), nil
	}
	id, ok := f[r.FileName]
	if !ok {
		return id, &identify.NeedsInputError{Guess: identify.Guess{TitleText: r.FileName,
			Candidates: []media.Title{dark}}, Reason: "nothing on TMDB is clearly it"}
	}
	id.Release = r
	return id, nil
}

type messages struct {
	mu   sync.Mutex
	sent []string
	text map[int]string
}

func (m *messages) Send(_ context.Context, _ chat.Chat, text string, _ int) (int, error) {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.sent = append(m.sent, text)
	m.text[100+len(m.sent)] = text
	return 100 + len(m.sent), nil
}

func (m *messages) Edit(_ context.Context, _ chat.Chat, id int, text string) error {
	m.mu.Lock()
	defer m.mu.Unlock()
	m.text[id] = text
	return nil
}

func (m *messages) of(id int) string {
	m.mu.Lock()
	defer m.mu.Unlock()
	return m.text[id]
}

type fakeJob struct{ attempt int }

func (fakeJob) ID() int64        { return 1 }
func (j fakeJob) Attempt() int   { return j.attempt }
func (fakeJob) MaxAttempts() int { return 5 }
func (fakeJob) Progress(string)  {}

type env struct {
	l          *Library
	db         *store.Store
	msgs       *messages
	root, down string
}

func setup(t *testing.T, ids Identifier) env {
	t.Helper()
	db, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	e := env{db: db, msgs: &messages{text: map[int]string{}}, root: t.TempDir(), down: t.TempDir()}
	e.l = New(e.root, tsTemplates, ids, db, e.msgs, nil, log)
	e.l.Register(jobs.NewRunner(db, log, jobs.Options{})) // not started: jobs only queue
	return e
}

// download puts a file in the downloads folder.
func (e env) download(t *testing.T, name, content string) string {
	t.Helper()
	p := filepath.Join(e.down, name)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func (e env) file(t *testing.T, r Request) {
	t.Helper()
	if err := (files{e.l}).Handle(context.Background(), fakeJob{1}, r); err != nil {
		t.Fatal(err)
	}
}

func (e env) waiting(t *testing.T) []Request {
	t.Helper()
	w, err := e.l.queue.Waiting(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	var out []Request
	for _, j := range w {
		out = append(out, j.Payload)
	}
	return out
}

// answer is what serve does with a reply to message id.
func (e env) answer(t *testing.T, id int, text string) {
	t.Helper()
	p, ok, err := e.db.Answered(context.Background(), 0, id)
	if err != nil || !ok || !Asks(p.Kind) {
		t.Fatalf("no question in message %d: %v", id, err)
	}
	if err := e.l.Answer(context.Background(), p, text); err != nil {
		t.Fatal(err)
	}
}

func readFile(t *testing.T, p string) string {
	t.Helper()
	b, err := os.ReadFile(p)
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func TestFilesAnEpisodeWithItsSubtitles(t *testing.T) {
	e := setup(t, fakeIdentifier{"Dark.S01E03.mkv": episode(dark, 3)})
	src := e.download(t, "Dark.S01E03.mkv", "video")
	e.download(t, "Dark.S01E03.en.srt", "subs")
	e.file(t, Request{Path: src, Name: "Dark.S01E03.mkv", Status: 9})

	dst := filepath.Join(e.root, "shows/German/Dark (2017)/Season 01/Dark S01E03")
	if readFile(t, dst+".mkv") != "video" || readFile(t, dst+".en.srt") != "subs" {
		t.Fatal("not filed with its subtitles")
	}
	if _, err := os.Stat(src); !os.IsNotExist(err) {
		t.Fatal("still in downloads")
	}
	if got := e.msgs.of(9); !strings.HasPrefix(got, "📚 Dark (2017) S01E03\nis in the library: shows/German") {
		t.Fatalf("status %q", got)
	}
}

func TestDuplicateAsksThenKeepsBoth(t *testing.T) {
	ids := fakeIdentifier{"Aasai.1995.mkv": media.Identified{Title: aasai, Release: media.Release{Quality: media.Quality{Resolution: "1080p"}}}}
	e := setup(t, ids)
	first := e.download(t, "Aasai.1995.mkv", "old")
	e.file(t, Request{Path: first, Name: "Aasai.1995.mkv", Status: 9})

	second := e.download(t, "Aasai.1995.mkv", "new")
	e.file(t, Request{Path: second, Name: "Aasai.1995.mkv", Status: 10})
	if got := e.msgs.of(10); !strings.Contains(got, "is already in the library:\n• movies/Tamil/Aasai (1995)/Aasai 1995.mkv") {
		t.Fatalf("not asked: %q", got)
	}
	if _, err := os.Stat(second); err != nil {
		t.Fatal("the download should wait in the downloads folder")
	}

	e.answer(t, 10, "maybe") // not an answer: asked again
	e.answer(t, 10, "Keep both")
	w := e.waiting(t)
	if len(w) != 1 || w[0].Decision != Keep {
		t.Fatalf("queued %+v", w)
	}
	e.file(t, w[0])
	dir := filepath.Join(e.root, "movies/Tamil/Aasai (1995)")
	if readFile(t, filepath.Join(dir, "Aasai 1995.mkv")) != "old" || readFile(t, filepath.Join(dir, "Aasai 1995 - 2.mkv")) != "new" {
		entries, _ := os.ReadDir(dir)
		t.Fatalf("both should be kept: %v", entries)
	}
}

func TestDuplicateReplaceAndSkip(t *testing.T) {
	e := setup(t, fakeIdentifier{"Dark.S01E03.mkv": episode(dark, 3), "Dark.S01E02-03.mkv": episode(dark, 2, 3)})
	e.file(t, Request{Path: e.download(t, "Dark.S01E03.mkv", "old"), Name: "Dark.S01E03.mkv", Status: 9})

	// a double episode that holds E03 is the same episode
	e.file(t, Request{Path: e.download(t, "Dark.S01E02-03.mkv", "double"), Name: "Dark.S01E02-03.mkv", Status: 10, Decision: Replace})
	season := filepath.Join(e.root, "shows/German/Dark (2017)/Season 01")
	entries, _ := os.ReadDir(season)
	if len(entries) != 1 || entries[0].Name() != "Dark S01E02-E03.mkv" {
		t.Fatalf("replace left %v", entries)
	}

	skipped := e.download(t, "Dark.S01E03.mkv", "again")
	e.file(t, Request{Path: skipped, Name: "Dark.S01E03.mkv", Status: 11, Decision: Skip})
	if _, err := os.Stat(skipped); !os.IsNotExist(err) {
		t.Fatal("a skipped download should be deleted")
	}
	if !strings.HasPrefix(e.msgs.of(11), "⏭") {
		t.Fatalf("status %q", e.msgs.of(11))
	}
}

func TestUnknownFileAsksForALink(t *testing.T) {
	e := setup(t, fakeIdentifier{})
	src := e.download(t, "video_2024.mkv", "x")
	// no status message (a file from an archive): the question is a reply of its own
	e.file(t, Request{Path: src, Name: "video_2024.mkv", ReplyTo: 7})
	if len(e.msgs.sent) != 1 || !strings.Contains(e.msgs.sent[0], "https://www.themoviedb.org/tv/70523") {
		t.Fatalf("asked %q", e.msgs.sent)
	}
	e.answer(t, 101, "no idea") // asked again
	e.answer(t, 101, "2")       // there is only one choice: asked again
	e.answer(t, 101, "it's https://www.themoviedb.org/tv/70523-dark")
	w := e.waiting(t)
	if len(w) != 1 || w[0].IDs.TMDB != 70523 || w[0].Kind != media.KindSeries || w[0].Status != 101 {
		t.Fatalf("queued %+v", w)
	}
	e.file(t, w[0])
	if _, err := os.Stat(filepath.Join(e.root, "shows/German/Dark (2017)/Season 01/Dark S01E04.mkv")); err != nil {
		t.Fatal(err)
	}
}

func TestQuietWithoutAStatusMessage(t *testing.T) {
	e := setup(t, fakeIdentifier{"Dark.S01E03.mkv": episode(dark, 3)})
	e.file(t, Request{Path: e.download(t, "Dark.S01E03.mkv", "v"), Name: "Dark.S01E03.mkv", ReplyTo: 7})
	if len(e.msgs.sent) != 0 {
		t.Fatalf("said %q", e.msgs.sent)
	}
}

func TestJellyfinScansAtMostOncePerInterval(t *testing.T) {
	var scans atomic.Int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method != http.MethodPost || r.URL.Path != "/Library/Refresh" || !strings.Contains(r.Header.Get("Authorization"), `Token="key"`) {
			t.Errorf("%s %s %q", r.Method, r.URL, r.Header.Get("Authorization"))
		}
		scans.Add(1)
		w.WriteHeader(http.StatusNoContent)
	}))
	defer srv.Close()
	j := NewJellyfin(srv.URL, "key", slog.New(slog.NewTextHandler(io.Discard, nil)))
	j.Every = 200 * time.Millisecond
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	go j.Run(ctx)

	for range 5 { // a season filed at once
		j.Changed()
	}
	time.Sleep(100 * time.Millisecond)
	if n := scans.Load(); n != 1 {
		t.Fatalf("%d scans after the first change", n)
	}
	j.Changed()
	j.Changed()
	time.Sleep(50 * time.Millisecond)
	if n := scans.Load(); n != 1 {
		t.Fatalf("scanned again within the interval: %d", n)
	}
	time.Sleep(300 * time.Millisecond)
	if n := scans.Load(); n != 2 {
		t.Fatalf("%d scans; the later changes should be one more", n)
	}
	var off *Jellyfin = NewJellyfin("", "", slog.Default())
	off.Changed() // without a URL it does nothing, and never blocks
	off.Changed()
}
