package download

import (
	"context"
	"os"
	"strings"
	"testing"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/chat"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/fetch"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/jdownloader"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/jobs"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
)

// fakeOpener returns its files for a DLC whose content it expects.
type fakeOpener struct {
	dir   string
	files []jdownloader.File
	read  string
}

func (o *fakeOpener) Dir() string { return o.dir }
func (o *fakeOpener) Open(_ context.Context, file string, tick func()) ([]jdownloader.File, error) {
	b, err := os.ReadFile(file)
	o.read = string(b)
	tick()
	return o.files, err
}

func mirror(host, name string, size int64) jdownloader.GrabbedLink {
	return jdownloader.GrabbedLink{Host: host, Name: name, URL: "https://" + host + "/" + name, BytesTotal: size}
}

func TestDLCQueuesAFilePerDownload(t *testing.T) {
	f := &fakeFetcher{files: map[int]string{4: "dlc-bytes"}}
	d, e, _ := setup(t, f)
	o := &fakeOpener{dir: t.TempDir(), files: []jdownloader.File{
		{Name: "Show S01E01.mkv", Size: 1000, Mirrors: []jdownloader.GrabbedLink{mirror("pixeldrain.com", "a", 1000), mirror("gofile.io", "a", 1000)}},
		{Name: "Show S01E02.mkv", Size: 2000, Mirrors: []jdownloader.GrabbedLink{mirror("filekeeper.net", "b", 2000)}},
	}}
	d.UseDLC(o)
	ct := Container{Name: "Show.dlc", Source: media.Location{Type: media.LocationTelegram, ChatID: 1, MessageID: 4},
		StatusChat: chat.Chat{ChannelID: 9}, ReplyTo: 4, Status: 1}
	if err := (containers{d}).Handle(context.Background(), fakeJob{3, 1, 3}, ct); err != nil {
		t.Fatal(err)
	}
	if o.read != "dlc-bytes" {
		t.Fatalf("opener read %q", o.read)
	}
	if entries, _ := os.ReadDir(o.dir); len(entries) != 0 {
		t.Fatalf("DLC file left behind: %v", entries)
	}
	waiting, err := d.queue.Waiting(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(waiting) != 2 {
		t.Fatalf("queued %d downloads", len(waiting))
	}
	first := waiting[0].Payload
	if first.Name != "Show S01E01.mkv" || len(first.Locations) != 2 || first.Locations[1].Host != "gofile.io" || first.StatusChat.ChannelID != 9 {
		t.Fatalf("download %+v", first)
	}
	// Each file gets its own status message, replying to the DLC.
	if len(e.sent) != 2 || !strings.HasPrefix(e.sent[0], "⏳ Show S01E01.mkv") {
		t.Fatalf("messages %q", e.sent)
	}
	if got := containerSummary("Show.dlc", o.files); !strings.Contains(got, "2 files") || !strings.Contains(got, "pixeldrain.com, gofile.io") {
		t.Fatalf("summary %q", got)
	}

	// The same DLC opened again joins the queued downloads instead of adding new ones.
	if err := (containers{d}).Handle(context.Background(), fakeJob{4, 1, 3}, ct); err != nil {
		t.Fatal(err)
	}
	if waiting, _ := d.queue.Waiting(context.Background(), 10); len(waiting) != 2 {
		t.Fatalf("queued %d downloads after a repeat", len(waiting))
	}
}

func TestDLCWithNothingOnlineIsPermanent(t *testing.T) {
	d, e, _ := setup(t, &fakeFetcher{files: map[int]string{4: "x"}})
	d.UseDLC(&fakeOpener{dir: t.TempDir()})
	err := (containers{d}).Handle(context.Background(), fakeJob{3, 1, 3},
		Container{Name: "Show.dlc", Source: media.Location{Type: media.LocationTelegram, MessageID: 4}, Status: 1})
	if !jobs.IsPermanent(err) || !strings.HasPrefix(e.last, "❌ Show.dlc") {
		t.Fatalf("err %v, status %q", err, e.last)
	}
}

func TestDLCDropWithoutJDownloader(t *testing.T) {
	d, e, _ := setup(t, &fakeFetcher{})
	if err := d.DropIn(context.Background(), DroppedFile{ChatID: 1, MessageID: 2, Name: "Show.dlc", DocumentID: 5}); err != nil {
		t.Fatal(err)
	}
	if len(e.sent) != 1 || !strings.Contains(e.sent[0], "JDOWNLOADER_URL") {
		t.Fatalf("sent %q", e.sent)
	}
}

func TestDLCDropQueuesContainer(t *testing.T) {
	d, e, _ := setup(t, &fakeFetcher{})
	d.UseDLC(&fakeOpener{dir: t.TempDir()})
	drop := DroppedFile{ChatID: 1, MessageID: 2, Name: "Show.dlc", DocumentID: 5}
	for range 2 {
		if err := d.DropIn(context.Background(), drop); err != nil {
			t.Fatal(err)
		}
	}
	if !strings.Contains(e.last, "already queued") {
		t.Fatalf("second drop: %q", e.last)
	}
	if w, _ := d.queue.Waiting(context.Background(), 10); len(w) != 0 {
		t.Fatalf("a DLC was queued as a download: %+v", w)
	}
}

// fallbackFetcher takes any host link, as JDownloader does.
type fallbackFetcher struct{ fakeFetcher }

func (fallbackFetcher) Name() string                     { return "jd" }
func (fallbackFetcher) CanFetch(loc media.Location) bool { return loc.Type == media.LocationHost }
func (fallbackFetcher) Fallback()                        {}

func TestFallbackIsLastAndNotALinkFinder(t *testing.T) {
	d, _, _ := setup(t, &fakeFetcher{})
	fb := &fallbackFetcher{}
	d.fetchers = append([]fetch.Fetcher{fb}, d.fetchers...) // listed first, still last resort
	if got := d.Links("see https://www.imdb.com/title/tt1 and https://x.io/Show.dlc"); len(got) != 1 || got[0].Type != media.LocationURL {
		t.Fatalf("links %+v", got)
	}
	if d.fetcherFor(media.Location{Type: media.LocationHost, Host: "gofile.io", URL: "https://gofile.io/d/a"}) != fb {
		t.Fatal("fallback not used for a host nothing else takes")
	}
}

// countingJob counts the calls that reset its stall timer.
type countingJob struct {
	fakeJob
	n *int
}

func (j countingJob) Progress(string) { *j.n++ }

func TestOnlyMovingBytesResetTheStallTimer(t *testing.T) {
	n := 0
	st := newStatus(&edits{}, nil, Request{Name: "x"}, countingJob{fakeJob{1, 1, 5}, &n})
	for _, b := range []int64{0, 0, 10, 10, 10, 20} {
		st.progress(context.Background(), fetch.Progress{Downloaded: b, Total: 100})
	}
	if n != 4 { // 0, 0 (nothing yet: still alive), 10, 20
		t.Fatalf("reset %d times", n)
	}
}
