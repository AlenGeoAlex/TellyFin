package web

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"testing"
	"time"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/index"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/jobs"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/store"
)

type fakeStore struct {
	channels []store.Channel
	files    []store.Hit // newest first
}

func (f fakeStore) Channels(context.Context) ([]store.Channel, error) { return f.channels, nil }

func (f fakeStore) GetChannel(_ context.Context, id int64) (store.Channel, error) {
	for _, c := range f.channels {
		if c.ID == id {
			return c, nil
		}
	}
	return store.Channel{}, store.ErrNotFound
}

func (f fakeStore) ChannelFiles(_ context.Context, _ int64, below, limit int) ([]store.Hit, error) {
	var out []store.Hit
	for _, h := range f.files {
		if (below == 0 || h.Places[0].MessageID < below) && len(out) < limit {
			out = append(out, h)
		}
	}
	return out, nil
}

func (fakeStore) OpenPrompts(context.Context) ([]store.OpenPrompt, error) {
	return []store.OpenPrompt{{ChatID: 7, MessageID: 5, Kind: "password", Name: "Pack.S01", AskedAt: time.Now()}}, nil
}

func (fakeStore) OpenQuestions(context.Context) ([]store.Question, error) { return nil, nil }

var (
	silo = store.Hit{ReleaseID: 41, Title: "Silo", Year: 2023, Season: 2, Episode: 4, Resolution: "1080p", Size: 1 << 30,
		Languages: []string{"ml"}, FileName: "Silo.S02E04.1080p.mkv", Places: []store.Place{{ChatID: 7, MessageID: 905, Channel: "Tamil HQ"}}}
	movie = store.Hit{ReleaseID: 50, Title: "Thudarum", Year: 2025, Resolution: "1080p", Size: 3 << 30, Languages: []string{"ml", "hi"},
		FileName: "Thudarum.2025.1080p.mkv", Places: []store.Place{{ChatID: 7, MessageID: 1, Channel: "Tamil HQ"}}}
)

type fakeCatalog struct{ query *string }

func (f fakeCatalog) Find(_ context.Context, text string, _ int) ([]store.Hit, error) {
	*f.query = text
	if text == "nothing" {
		return nil, nil
	}
	return []store.Hit{silo}, nil
}

func (fakeCatalog) Titles(_ context.Context, q store.TitleQuery) ([]store.TitleSummary, int, error) {
	all := []store.TitleSummary{
		{Key: "thudarum", Title: "Thudarum", Year: 2025, Files: 2, Channels: 1, Resolutions: []string{"1080p"}, Languages: []string{"ml"}},
		{Key: "silo", Title: "Silo", Year: 2023, Series: true, Files: 3},
	}
	if q.Text != "" {
		all = all[:1]
	}
	return all, len(all), nil
}

func (fakeCatalog) Title(_ context.Context, key string, _ int) (index.Title, error) {
	switch key {
	case "thudarum":
		return index.Title{TitleSummary: store.TitleSummary{Key: key, Title: "Thudarum", Year: 2025, Files: 1}, Movie: []store.Hit{movie}}, nil
	case "silo":
		e5 := silo
		e5.ReleaseID, e5.Episode, e5.Resolution = 42, 5, "720p"
		had := silo
		had.ReleaseID, had.Episode, had.Fetched = 43, 3, true
		return index.Title{TitleSummary: store.TitleSummary{Key: key, Title: "Silo", Year: 2023, Series: true, Files: 3},
			Seasons: []index.Season{{Number: 2, Episodes: []index.Episode{
				{Number: 3, Files: []store.Hit{had}}, {Number: 4, Files: []store.Hit{silo}}, {Number: 5, Files: []store.Hit{e5}}}}}}, nil
	}
	return index.Title{}, store.ErrNotFound
}

type fakeDownloads struct{ got *[]int64 }

func (f fakeDownloads) Get(_ context.Context, id int64) error {
	if id == 99 {
		return errors.New("none of the posts with this file are left")
	}
	*f.got = append(*f.got, id)
	return nil
}

type fakeJobs struct{}

func (fakeJobs) Running() []jobs.Status {
	return []jobs.Status{{ID: 11, Kind: "download", Attempt: 1, Message: "⬇️ Silo.S02E04.mkv 41% · 8 MB/s", Started: time.Now().Add(-time.Minute)}}
}

func (fakeJobs) Queued(context.Context, int) ([]jobs.Info, error) {
	return []jobs.Info{{ID: 12, Kind: "index_backfill", State: "available", ChannelID: 7, At: time.Now()},
		{ID: 13, Kind: "download", State: "retryable", Name: "Dark.S01E01.mkv", Error: "pixeldrain: 503", At: time.Now().Add(time.Minute)}}, nil
}

func (fakeJobs) Finished(context.Context, int) ([]jobs.Info, error) {
	return []jobs.Info{{ID: 9, Kind: "file", State: "completed", Name: "Aasai.1995.mkv", At: time.Now().Add(-time.Hour)},
		{ID: 8, Kind: "download", State: "discarded", Name: "Gone.mkv", Error: "the post was deleted", At: time.Now().Add(-2 * time.Hour)}}, nil
}

type env struct {
	srv       *httptest.Server
	query     *string
	queued    *[]int64
	connected *bool
}

func site(t *testing.T) env {
	t.Helper()
	var files []store.Hit
	for id := 960; id > 900; id-- { // 60 files: more than a page
		files = append(files, store.Hit{Title: "Dark", Season: 1, Episode: id - 900, FileName: "Dark.mkv",
			PostedAt: time.Now().Add(-time.Hour), Places: []store.Place{{ChatID: 7, MessageID: id}}})
	}
	e := env{query: new(string), queued: new([]int64), connected: new(bool)}
	*e.connected = true
	s, err := New(Deps{
		Store: fakeStore{channels: []store.Channel{
			{ID: 7, Title: "Tamil HQ", Username: "tamilhq", Indexed: true, LastMessageID: 1000, BackfillCursor: 250, Releases: 60},
			{ID: 8, Title: "Friends <drop>", DropIn: true, BackfillDone: true},
		}, files: files},
		Catalog: fakeCatalog{e.query}, Download: fakeDownloads{e.queued}, Jobs: fakeJobs{},
		Healthy: func() error {
			if !*e.connected {
				return errors.New("not connected to Telegram")
			}
			return nil
		},
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	e.srv = httptest.NewServer(s.Handler())
	t.Cleanup(e.srv.Close)
	return e
}

func do(t *testing.T, req *http.Request) (int, string) {
	t.Helper()
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func get(t *testing.T, url string, header ...string) (int, string) {
	t.Helper()
	req, _ := http.NewRequest("GET", url, nil)
	for i := 0; i+1 < len(header); i += 2 {
		req.Header.Set(header[i], header[i+1])
	}
	return do(t, req)
}

func TestPages(t *testing.T) {
	e := site(t)
	for _, c := range []struct {
		path   string
		header []string
		status int
		has    []string
		hasNot []string
	}{
		{"/", nil, 200, []string{`href="/title?k=thudarum&amp;y=2025"`, "Malayalam", "series", "2 titles", `aria-current="page">Titles`}, []string{"<no value>"}},
		{"/?q=thu", nil, 200, []string{"Thudarum"}, []string{"Silo"}},
		{"/title?k=thudarum&y=2025", nil, 200, []string{"Versions", "Malayalam, Hindi", "3.0 GiB", `"id": "50"`, "Tamil HQ"}, []string{"Season"}},
		// E03 was downloaded: the plan is E04 and E05; picking 1080p flags E05 (720p only).
		{"/title?k=silo&y=2023", nil, 200, []string{"Season 2", "E03 <span class=\"ok\"", "✓ have", "S02 E04", "S02 E05",
			`name="id" value="41"`, `name="id" value="42"`, "Download 2 files"}, []string{`name="id" value="43"`}},
		{"/title?k=silo&y=2023&res=1080p", []string{"HX-Target", "plan"}, 200, []string{`id="plan"`, "≠", `<option selected>1080p</option>`},
			[]string{"<html", "Season 2</strong>"}},
		{"/title?k=nope", nil, 404, nil, nil},
		{"/channels", nil, 200, []string{`href="/channels/7"`, "@tamilhq", "75%", "Friends &lt;drop&gt;", `hx-disinherit="*"`}, nil},
		{"/channels/7", nil, 200, []string{"S01E60", "S01E11", `?below=911`, `href="https://t.me/c/7/960"`}, []string{"S01E10"}},
		{"/channels/7?below=911", nil, 200, []string{"S01E10", "S01E01"}, []string{"<html", "S01E11", "?below="}},
		{"/channels/99", nil, 404, nil, nil},
		{"/search?q=silo+s2e4", nil, 200, []string{"Silo", "S02E04", "1.0 GiB", `href="/title?k=silo&amp;y=2023"`, `value="silo s2e4"`, "1 file,"}, nil},
		{"/search?q=nothing", nil, 200, []string{"Nothing indexed matches"}, nil},
		{"/status", nil, 200, []string{"Connected to Telegram", "archive password", "Pack.S01", "in Tamil HQ", "41% · 8 MB/s",
			"🗂 backfill", "Tamil HQ", "pixeldrain: 503", "retry", "Aasai.1995.mkv", "done", "failed", "the post was deleted", "Backfilling"}, nil},
		{"/status", []string{"HX-Target", "live"}, 200, []string{`id="live"`}, []string{"<html"}},
		{"/static/htmx.min.js", nil, 200, []string{"htmx"}, nil},
		{"/healthz", nil, 200, []string{"ok"}, nil},
	} {
		status, body := get(t, e.srv.URL+c.path, c.header...)
		if status != c.status {
			t.Errorf("%s: status %d", c.path, status)
			continue
		}
		for _, s := range c.has {
			if !strings.Contains(body, s) {
				t.Errorf("%s: missing %q", c.path, s)
			}
		}
		for _, s := range c.hasNot {
			if strings.Contains(body, s) {
				t.Errorf("%s: should not have %q", c.path, s)
			}
		}
	}
	if *e.query != "nothing" {
		t.Errorf("search got %q", *e.query)
	}
	*e.connected = false
	if status, body := get(t, e.srv.URL+"/status"); status != 200 || !strings.Contains(body, "Not connected") {
		t.Errorf("status while disconnected: %d", status)
	}
	if status, _ := get(t, e.srv.URL+"/healthz"); status != 503 {
		t.Errorf("healthz while disconnected: %d", status)
	}
}

func TestDownload(t *testing.T) {
	e := site(t)
	post := func(site string, ids ...string) (int, string) {
		form := url.Values{"id": ids}
		req, _ := http.NewRequest("POST", e.srv.URL+"/download", strings.NewReader(form.Encode()))
		req.Header.Set("Content-Type", "application/x-www-form-urlencoded")
		req.Header.Set("Sec-Fetch-Site", site)
		return do(t, req)
	}
	if status, body := post("same-origin", "50"); status != 200 || !strings.Contains(body, "queued") {
		t.Fatalf("one file: %d %q", status, body)
	}
	if status, body := post("same-origin", "41", "42"); status != 200 || !strings.Contains(body, "2 files queued") {
		t.Fatalf("a season: %d %q", status, body)
	}
	if status, body := post("same-origin", "41", "99"); status != 200 || !strings.Contains(body, "1 of 2 queued") || !strings.Contains(body, "#99") {
		t.Errorf("one failing: %d %q", status, body)
	}
	if status, _ := post("cross-site", "50"); status != http.StatusForbidden {
		t.Errorf("a download from another site must be refused: %d", status)
	}
	if status, _ := post("same-origin"); status != http.StatusBadRequest {
		t.Errorf("no files: %d", status)
	}
	if got := *e.queued; len(got) != 4 || got[0] != 50 || got[3] != 41 {
		t.Errorf("queued %v", got)
	}
	if status, _ := get(t, e.srv.URL+"/download"); status != http.StatusMethodNotAllowed {
		t.Errorf("GET /download: %d", status)
	}
}
