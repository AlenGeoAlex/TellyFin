package web

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/store"
)

type fakeIndex struct {
	channels []store.Channel
	files    []store.Hit // newest first
}

func (f fakeIndex) Channels(context.Context) ([]store.Channel, error) { return f.channels, nil }

func (f fakeIndex) GetChannel(_ context.Context, id int64) (store.Channel, error) {
	for _, c := range f.channels {
		if c.ID == id {
			return c, nil
		}
	}
	return store.Channel{}, store.ErrNotFound
}

func (f fakeIndex) ChannelFiles(_ context.Context, _ int64, below, limit int) ([]store.Hit, error) {
	var out []store.Hit
	for _, h := range f.files {
		if (below == 0 || h.Places[0].MessageID < below) && len(out) < limit {
			out = append(out, h)
		}
	}
	return out, nil
}

type fakeFinder struct{ got *string }

func (f fakeFinder) Find(_ context.Context, text string, _ int) ([]store.Hit, error) {
	*f.got = text
	if text == "nothing" {
		return nil, nil
	}
	return []store.Hit{{Title: "Silo", Year: 2023, Season: 2, Episode: 4, Resolution: "1080p", Size: 1 << 30,
		FileName: "Silo.S02E04.1080p.mkv", Places: []store.Place{{ChatID: 7, MessageID: 905, Channel: "Tamil HQ"}}}}, nil
}

func site(t *testing.T, connected *bool) (*httptest.Server, *string) {
	t.Helper()
	var files []store.Hit
	for id := 960; id > 900; id-- { // 60 files: more than a page
		files = append(files, store.Hit{Title: "Dark", Season: 1, Episode: id - 900, FileName: "Dark.mkv",
			PostedAt: time.Now().Add(-time.Hour), Places: []store.Place{{ChatID: 7, MessageID: id}}})
	}
	idx := fakeIndex{channels: []store.Channel{
		{ID: 7, Title: "Tamil HQ", Username: "tamilhq", Indexed: true, LastMessageID: 1000, BackfillCursor: 250, Releases: 60},
		{ID: 8, Title: "Friends <drop>", DropIn: true, BackfillDone: true},
	}, files: files}
	var query string
	s, err := New(idx, fakeFinder{&query}, func() error {
		if !*connected {
			return errors.New("not connected to Telegram")
		}
		return nil
	}, slog.New(slog.DiscardHandler))
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(s.Handler())
	t.Cleanup(srv.Close)
	return srv, &query
}

func get(t *testing.T, url string) (int, string) {
	t.Helper()
	resp, err := http.Get(url)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	b, _ := io.ReadAll(resp.Body)
	return resp.StatusCode, string(b)
}

func TestPages(t *testing.T) {
	connected := true
	srv, query := site(t, &connected)

	for _, c := range []struct {
		path   string
		status int
		has    []string
		hasNot []string
	}{
		{"/", 200, []string{`href="/channels/7"`, "@tamilhq", "75%", "Friends &lt;drop&gt;", "drop", "2 channels · 60 files", `hx-trigger="every 30s"`,
			`hx-disinherit="*"`}, // or channel links inherit the refresh's hx-select and swap in nothing
			[]string{"<no value>"}},
		{"/channels/7", 200, []string{"S01E60", "S01E11", `?below=911`, `href="https://t.me/c/7/960"`, "1 hour ago"},
			[]string{"S01E10"}},
		{"/channels/7?below=911", 200, []string{"S01E10", "S01E01"}, []string{"<html", "S01E11", "?below="}},
		{"/channels/99", 404, nil, nil},
		{"/channels/x", 404, nil, nil},
		{"/search?q=silo+s2e4", 200, []string{"Silo", "(2023)", "S02E04", "1.0 GiB", `href="https://t.me/c/7/905"`, "Tamil HQ", `value="silo s2e4"`, "1 file,"}, nil},
		{"/search?q=nothing", 200, []string{"Nothing indexed matches"}, nil},
		{"/search", 200, []string{"Type a title"}, nil},
		{"/static/htmx.min.js", 200, []string{"htmx"}, nil},
		{"/static/pico.min.css", 200, []string{"Pico CSS"}, nil},
		{"/healthz", 200, []string{"ok"}, nil},
	} {
		status, body := get(t, srv.URL+c.path)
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
	if *query != "nothing" {
		t.Errorf("search got %q", *query)
	}

	connected = false
	if status, body := get(t, srv.URL+"/healthz"); status != 503 || !strings.Contains(body, "Telegram") {
		t.Errorf("healthz while disconnected: %d %q", status, body)
	}
}
