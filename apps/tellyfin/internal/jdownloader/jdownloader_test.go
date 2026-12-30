package jdownloader

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/fetch"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
)

func init() { pollEvery = time.Millisecond }

// fakeJD is a JDownloader that resolves every added link into links, after one poll still
// UNKNOWN, and finishes a download by writing a file into the folder it was given.
type fakeJD struct {
	mu        sync.Mutex
	links     []GrabbedLink
	shared    Folder
	added     []map[string]any
	dest      string // container path of the last package's folder
	polls     int
	removed   []string
	skipped   bool
	downloads bool // links moved to the download list
}

func (f *fakeJD) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out any = true
	switch r.URL.Path {
	case "/linkgrabberv2/addLinks":
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.added = append(f.added, body)
		f.dest, _ = body["destinationFolder"].(string)
		out = map[string]any{"data": map[string]any{"id": 7}}
	case "/linkgrabberv2/queryLinks":
		f.polls++
		links := append([]GrabbedLink(nil), f.links...)
		if f.polls == 1 {
			links[0].Availability = "UNKNOWN"
		}
		out = map[string]any{"data": links}
	case "/linkgrabberv2/moveToDownloadlist":
		f.downloads = true
	case "/downloadsV2/queryLinks":
		var list []DownloadLink
		for _, l := range f.links {
			if l.Availability == "OFFLINE" {
				continue
			}
			list = append(list, DownloadLink{UUID: l.UUID, Name: l.Name, BytesLoaded: 4, BytesTotal: 4, Finished: !f.skipped, Skipped: f.skipped, Status: "Finished"})
			dir := filepath.Join(f.shared.Local, strings.TrimPrefix(f.dest, f.shared.Container))
			_ = os.MkdirAll(dir, 0o755)
			_ = os.WriteFile(filepath.Join(dir, l.Name), []byte("data"), 0o600)
		}
		out = map[string]any{"data": list}
	case "/linkgrabberv2/removeLinks", "/downloadsV2/removeLinks":
		f.removed = append(f.removed, r.URL.Path+" "+r.URL.Query().Get("linkIds"))
	case "/downloadcontroller/start":
	default:
		http.NotFound(w, r)
		return
	}
	_ = json.NewEncoder(w).Encode(out)
}

func serve(t *testing.T, links ...GrabbedLink) (*fakeJD, *Client) {
	t.Helper()
	f := &fakeJD{links: links, shared: Folder{Local: t.TempDir(), Container: "/shared/dlcs"}}
	srv := httptest.NewServer(f)
	t.Cleanup(srv.Close)
	return f, NewClient(srv.URL + "/")
}

func TestFetcherDownloadsAndCleansUp(t *testing.T) {
	jd, c := serve(t, GrabbedLink{UUID: 11, Host: "gofile.io", Name: "Dune.mkv", Availability: "ONLINE", BytesTotal: 4})
	f := NewFetcher(c, jd.shared)
	dest := filepath.Join(t.TempDir(), "x.part")
	loc := media.Location{Type: media.LocationHost, Host: "gofile.io", URL: "https://gofile.io/d/abc"}
	res, err := f.Fetch(context.Background(), loc, dest, func(fetch.Progress) {})
	if err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dest); string(got) != "data" || res.Name != "Dune.mkv" {
		t.Fatalf("file %q, name %q", got, res.Name)
	}
	if jd.added[0]["links"] != loc.URL || !strings.HasPrefix(jd.dest, "/shared/dlcs/.incoming/tellyfin-") {
		t.Fatalf("added %v", jd.added[0])
	}
	if len(jd.removed) != 2 || !strings.Contains(jd.removed[0], "[11]") {
		t.Fatalf("removed %v", jd.removed)
	}
	if entries, _ := os.ReadDir(filepath.Join(jd.shared.Local, ".incoming")); len(entries) != 0 {
		t.Fatalf("incoming folder left behind: %v", entries)
	}
}

func TestFetcherOfflineIsGone(t *testing.T) {
	jd, c := serve(t, GrabbedLink{UUID: 11, Name: "Dune.mkv", Availability: "OFFLINE"})
	_, err := NewFetcher(c, jd.shared).Fetch(context.Background(), media.Location{Type: media.LocationHost, URL: "https://x.io/a"},
		filepath.Join(t.TempDir(), "x"), func(fetch.Progress) {})
	if !errors.Is(err, fetch.ErrGone) || jd.downloads {
		t.Fatalf("err %v, downloaded %v", err, jd.downloads)
	}
}

func TestFetcherSkipped(t *testing.T) {
	jd, c := serve(t, GrabbedLink{UUID: 11, Name: "Dune.mkv", Availability: "ONLINE"})
	jd.skipped = true
	_, err := NewFetcher(c, jd.shared).Fetch(context.Background(), media.Location{Type: media.LocationHost, URL: "https://x.io/a"},
		filepath.Join(t.TempDir(), "x"), func(fetch.Progress) {})
	if err == nil || !strings.Contains(err.Error(), "skipped") {
		t.Fatal(err)
	}
}

func TestDLCOpen(t *testing.T) {
	jd, c := serve(t,
		GrabbedLink{UUID: 1, Host: "pixeldrain.com", Name: "Show S01E01.mkv", Availability: "ONLINE", BytesTotal: 1000},
		GrabbedLink{UUID: 2, Host: "filekeeper.net", Name: "Show S01E01.mkv", Availability: "ONLINE", BytesTotal: 1000},
		GrabbedLink{UUID: 3, Host: "pixeldrain.com", Name: "Show S01E02.mkv", Availability: "ONLINE", BytesTotal: 2000},
	)
	d := NewDLC(c, jd.shared)
	files, err := d.Open(context.Background(), filepath.Join(d.Dir(), "tellyfin-5.dlc"), func() {})
	if err != nil {
		t.Fatal(err)
	}
	if jd.added[0]["links"] != "file:///shared/dlcs/tellyfin-5.dlc" {
		t.Fatalf("added %v", jd.added[0]["links"])
	}
	if len(files) != 2 || len(files[0].Mirrors) != 2 || files[1].Size != 2000 {
		t.Fatalf("files %+v", files)
	}
	if len(jd.removed) != 1 || !strings.Contains(jd.removed[0], "[1,2,3]") {
		t.Fatalf("removed %v", jd.removed)
	}
}

func TestGroupMirrors(t *testing.T) {
	files := groupMirrors([]GrabbedLink{
		{UUID: 1, Host: "pixeldrain.com", Name: "A.mkv", Availability: "ONLINE", BytesTotal: 1_000_000},
		{UUID: 2, Host: "filekeeper.net", Name: "A.mkv", Availability: "ONLINE", BytesTotal: 1_000_000},
		{UUID: 3, Host: "pixeldrain.com", Name: "B.mkv", Availability: "ONLINE", BytesTotal: 5_000_000},
		{UUID: 4, Host: "rapidgator.net", Name: "C.mkv", Availability: "OFFLINE", BytesTotal: 7},
		{UUID: 5, Host: "send.now", Name: "xk2j9a", Availability: "ONLINE", BytesTotal: 5_000_000}, // exact size: B
		{UUID: 6, Host: "send.now", Name: "pp81kq", Availability: "ONLINE", BytesTotal: 1_000_050}, // rounded: A
		{UUID: 7, Host: "send.now", Name: "zz0000", Availability: "ONLINE", BytesTotal: 3_000_000}, // matches nothing
		{UUID: 8, Host: "send.now", Name: "nosize", Availability: "ONLINE"},
	})
	got := map[string][]int64{}
	for _, f := range files {
		got[f.Name] = ids(f.Mirrors)
	}
	if len(files) != 2 || len(got["A.mkv"]) != 3 || len(got["B.mkv"]) != 2 {
		t.Fatalf("files %v", got)
	}
}
