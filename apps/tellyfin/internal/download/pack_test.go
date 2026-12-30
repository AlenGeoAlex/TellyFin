package download

import (
	"context"
	"os"
	"path/filepath"
	"reflect"
	"regexp"
	"strconv"
	"strings"
	"testing"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/chat"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/jdownloader"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/jobs"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/parse"
)

func TestParseHints(t *testing.T) {
	for text, want := range map[string]Hints{
		"pwd 671":                        {Password: "671"},
		"Password: abc e3":               {Password: "abc", Episodes: []EpRange{{First: 3, Last: 3}}},
		"S01E02-E05":                     {Episodes: []EpRange{{Season: 1, First: 2, Last: 5}}},
		"e3-5 and ep 7":                  {Episodes: []EpRange{{First: 3, Last: 5}, {First: 7, Last: 7}}},
		"Movie 2024 x265 E-AC3 1080p":    {},
		"https://themoviedb.org/tv/1399": {IDs: media.IDs{TMDB: 1399}, Kind: media.KindSeries},
		"see https://www.imdb.com/title/tt0133093/ e2": {IDs: media.IDs{IMDB: "tt0133093"}, Episodes: []EpRange{{First: 2, Last: 2}}},
		"https://pixeldrain.com/u/e3abc":               {},
	} {
		if got := ParseHints(text); !reflect.DeepEqual(got, want) {
			t.Errorf("%q: %+v, want %+v", text, got, want)
		}
	}
	h := ParseHints("s01e2-3")
	for _, c := range []struct {
		season int
		eps    []int
		want   bool
	}{{1, []int{2}, true}, {1, []int{4}, false}, {2, []int{3}, false}, {0, []int{3}, true}, {1, nil, false}} {
		if got := h.Wants(c.season, c.eps); got != c.want {
			t.Errorf("s%d %v: %v", c.season, c.eps, got)
		}
	}
	if !(Hints{}).Wants(0, nil) {
		t.Error("no hints should want everything")
	}
}

// fakeParser reads SxxEyy.
type fakeParser struct{}

var sxe = regexp.MustCompile(`(?i)s(\d+)e(\d+)`)

func (fakeParser) Parse(_ context.Context, name, _ string) (parse.Result, error) {
	m := sxe.FindStringSubmatch(name)
	if m == nil {
		return parse.Result{}, nil
	}
	s, _ := strconv.Atoi(m[1])
	e, _ := strconv.Atoi(m[2])
	return parse.Result{Season: s, Episodes: []int{e}}, nil
}

func fixture(t *testing.T, name string) string {
	t.Helper()
	b, err := os.ReadFile(filepath.Join("..", "archive", "testdata", name))
	if err != nil {
		t.Fatal(err)
	}
	return string(b)
}

func unpackWaiting(t *testing.T, d *Downloads) []jobs.Waiting[Unpack] {
	t.Helper()
	w, err := d.unpacks.Waiting(context.Background(), 10)
	if err != nil {
		t.Fatal(err)
	}
	return w
}

// A locked zip: downloaded, queued for extraction, asked for its password, answered,
// extracted, and the password remembered.
func TestLockedArchiveAsksForPassword(t *testing.T) {
	ctx := context.Background()
	f := &fakeFetcher{files: map[int]string{1: fixture(t, "locked.zip")}}
	d, e, dir := setup(t, f)
	filer := &fakeFiler{}
	d.UseLibrary(filer)
	where := chat.Chat{ChannelID: 5, AccessHash: 6}
	r := req("Show.S01.zip", 1)
	r.StatusChat = where
	if err := d.Handle(ctx, fakeJob{1, 1, 5}, r); err != nil {
		t.Fatal(err)
	}
	w := unpackWaiting(t, d)
	if len(w) != 1 || w[0].Payload.Set != "Show.S01" || !strings.Contains(e.last, "extracting it as job") {
		t.Fatalf("queued %+v, status %q", w, e.last)
	}

	u := w[0].Payload
	if err := (unpacks{d}).Handle(ctx, fakeJob{2, 1, 3}, u); err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(e.last, "🔒 Show.S01 is locked") {
		t.Fatalf("status %q", e.last)
	}
	statusID := len(e.sent)                                                   // the extract job's own status message
	answer := func(where chat.Chat, replyTo int, text string) (bool, error) { // what serve does with a reply
		p, ok, err := d.store.Answered(ctx, where.ChannelID, replyTo)
		if !ok || err != nil || !Asks(p.Kind) {
			return false, err
		}
		return true, d.Answer(ctx, p, text)
	}
	if ok, err := answer(where, statusID+1, "secret"); ok || err != nil {
		t.Fatalf("a reply to another message answered: %v %v", ok, err)
	}
	if ok, err := answer(chat.SavedMessages, statusID, "secret"); ok || err != nil {
		t.Fatalf("a reply in another chat answered: %v %v", ok, err)
	}
	if ok, err := answer(where, statusID, "pwd: secret"); !ok || err != nil {
		t.Fatalf("answer: %v %v", ok, err)
	}
	var again Unpack
	for _, w := range unpackWaiting(t, d) {
		if w.Payload.Hints.Password == "secret" {
			again = w.Payload
		}
	}
	if again.Status != statusID {
		t.Fatalf("not queued again with the password: %+v", unpackWaiting(t, d))
	}
	if err := (unpacks{d}).Handle(ctx, fakeJob{3, 1, 3}, again); err != nil {
		t.Fatal(err)
	}
	for _, name := range []string{"Show S01E01.mkv", "Show S01E02.mkv"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err != nil {
			t.Fatal(err)
		}
	}
	for _, name := range []string{"show-sample.mkv", "info.nfo"} {
		if _, err := os.Stat(filepath.Join(dir, name)); err == nil {
			t.Fatalf("%s extracted", name)
		}
	}
	if _, err := os.Stat(d.packDir(u.Key)); !os.IsNotExist(err) {
		t.Fatalf("pack folder kept: %v", err)
	}
	if !strings.HasPrefix(e.last, "✅ Show.S01: 2 files") || !strings.Contains(e.last, "Filing them into the library") {
		t.Fatalf("status %q", e.last)
	}
	// each video is filed on its own, asking (if it must) in a reply to the extract's message
	if len(filer.got) != 2 || filer.got[0].Status != 0 || filer.got[0].ReplyTo != statusID || filer.got[0].StatusChat != where {
		t.Fatalf("filing %+v", filer.got)
	}
	if pw, _ := d.store.Passwords(ctx, 5); len(pw) != 1 || pw[0] != "secret" {
		t.Fatalf("remembered %v", pw)
	}
}

// A remembered password is tried without asking, and episode hints pick the files.
func TestKnownPasswordAndEpisodeHint(t *testing.T) {
	ctx := context.Background()
	f := &fakeFetcher{files: map[int]string{1: fixture(t, "locked.zip")}}
	d, e, dir := setup(t, f)
	d.UseParser(fakeParser{})
	_ = d.store.RememberPassword(ctx, "secret")
	r := req("Show.S01.zip", 1)
	r.Hints = ParseHints("e2")
	if err := d.Handle(ctx, fakeJob{1, 1, 5}, r); err != nil {
		t.Fatal(err)
	}
	w := unpackWaiting(t, d)
	if err := (unpacks{d}).Handle(ctx, fakeJob{2, 1, 3}, w[0].Payload); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "Show S01E02.mkv")); err != nil {
		t.Fatal(err)
	}
	if _, err := os.Stat(filepath.Join(dir, "Show S01E01.mkv")); err == nil || !strings.Contains(e.last, "1 file") {
		t.Fatalf("episode 1 extracted too; status %q", e.last)
	}
}

// Parts of a split archive, dropped one by one, meet in one folder; the last starts the
// extraction. Without a list of parts, "all here" means the archive opens.
func TestSplitArchiveWaitsForItsParts(t *testing.T) {
	ctx := context.Background()
	f := &fakeFetcher{files: map[int]string{}}
	for i := 1; i <= 6; i++ {
		f.files[i] = fixture(t, "multi.7z.00"+strconv.Itoa(i))
	}
	d, e, _ := setup(t, f)
	for _, i := range []int{3, 1, 6, 2, 5} {
		if err := d.Handle(ctx, fakeJob{i, 1, 5}, req("multi.7z.00"+strconv.Itoa(i), i)); err != nil {
			t.Fatal(err)
		}
		if w := unpackWaiting(t, d); len(w) != 0 {
			t.Fatalf("extraction queued after part %d", i)
		}
	}
	if !strings.Contains(e.last, "waiting for its other parts") {
		t.Fatalf("status %q", e.last)
	}
	if err := d.Handle(ctx, fakeJob{4, 1, 5}, req("multi.7z.004", 4)); err != nil {
		t.Fatal(err)
	}
	if w := unpackWaiting(t, d); len(w) != 1 {
		t.Fatalf("queued %d extractions", len(w))
	}
}

// With the parts listed (from a DLC), readiness is just their presence.
func TestPackReadyWithKnownParts(t *testing.T) {
	dir := t.TempDir()
	parts := []string{"S.part1.rar", "S.part2.rar"}
	_ = os.WriteFile(filepath.Join(dir, "S.part1.rar"), []byte("x"), 0o600)
	if packReady(dir, parts) {
		t.Fatal("ready with a part missing")
	}
	_ = os.WriteFile(filepath.Join(dir, "S.part2.rar"), []byte("x"), 0o600)
	if !packReady(dir, parts) {
		t.Fatal("not ready with every part")
	}
}

func TestDLCPicksEpisodesAndGroupsParts(t *testing.T) {
	d, _, _ := setup(t, &fakeFetcher{})
	d.UseParser(fakeParser{})
	file := func(name string) jdownloader.File { return jdownloader.File{Name: name} }
	keep, parts, left := d.pickFiles(context.Background(), []jdownloader.File{
		file("Show.S01E01.mkv"), file("Show.S01E02.mkv"), file("Show.S01E03.mkv"),
		file("Pack.part1.rar"), file("Pack.part2.rar"),
	}, ParseHints("e2-3"))
	var names []string
	for _, f := range keep {
		names = append(names, f.Name)
	}
	if strings.Join(names, ",") != "Show.S01E02.mkv,Show.S01E03.mkv,Pack.part1.rar,Pack.part2.rar" || left != 1 {
		t.Fatalf("kept %v, left %d", names, left)
	}
	if len(parts["Pack.part2.rar"]) != 2 || parts["Show.S01E02.mkv"] != nil {
		t.Fatalf("parts %v", parts)
	}
}

func TestSplitPartsAreMedia(t *testing.T) {
	for _, n := range []string{"Film.7z.001", "Show.r00", "Show.part2.rar"} {
		if !media.IsMediaName(n) {
			t.Errorf("%s not counted", n)
		}
	}
}
