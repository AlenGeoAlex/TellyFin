package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestChannelIndexState(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()

	if err := s.SetIndexed(ctx, 7, true); !errors.Is(err, ErrNotFound) {
		t.Fatalf("unknown channel: %v", err)
	}
	must(0, s.SaveChannel(ctx, Channel{ID: 7, AccessHash: 1, Title: "Tamil HQ", Username: "tamilhq"}))(t)
	must(0, s.SetIndexed(ctx, 7, true))(t)

	c := must(s.GetChannel(ctx, 7))(t)
	if !c.Indexed || c.BackfillDone || c.BackfillCursor != 0 {
		t.Fatalf("new opt-in should start backfill from the newest: %+v", c)
	}

	must(0, s.SetBackfillCursor(ctx, 7, 500, false))(t)
	must(0, s.SeenMessage(ctx, 7, 900))(t)
	must(0, s.SeenMessage(ctx, 7, 800))(t) // never moves backwards
	must(0, s.SaveChannel(ctx, Channel{ID: 7, AccessHash: 2, Title: "Tamil HQ 2"}))(t)
	c = must(s.GetChannel(ctx, 7))(t)
	if c.BackfillCursor != 500 || c.LastMessageID != 900 || c.Title != "Tamil HQ 2" || c.AccessHash != 2 || !c.Indexed {
		t.Fatalf("after progress and rename: %+v", c)
	}

	must(0, s.SetBackfillCursor(ctx, 7, 0, true))(t)
	must(0, s.SetIndexed(ctx, 7, false))(t)
	must(0, s.SetIndexed(ctx, 7, true))(t) // opting in again does not redo a finished backfill
	if c = must(s.GetChannel(ctx, 7))(t); !c.BackfillDone {
		t.Fatalf("backfill restarted: %+v", c)
	}
	if list := must(s.IndexedChannels(ctx))(t); len(list) != 1 {
		t.Fatalf("indexed: %+v", list)
	}
}

func TestAddReleaseDedupes(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	r := NewRelease{ChatID: 1, MessageID: 10, DocumentID: 555, FileName: "Silo.S02E04.1080p.mkv",
		Kind: "episode", Title: "Silo", Season: 2, Episode: 4}

	id, added := must2(s.AddRelease(ctx, r))(t)
	if !added {
		t.Fatal("first add should add")
	}
	if again, added := must2(s.AddRelease(ctx, r))(t); added || again != id {
		t.Fatal("the same message must not add twice")
	}
	fwd := r
	fwd.ChatID, fwd.MessageID = 2, 99 // the same file forwarded to another channel
	if same, added := must2(s.AddRelease(ctx, fwd))(t); added || same != id {
		t.Fatal("a forwarded copy must become a second place for the same release")
	}
	hits := must(s.Search(ctx, Query{Text: "silo"}))(t)
	if len(hits) != 1 || len(hits[0].Places) != 2 {
		t.Fatalf("hits: %+v", hits)
	}
}

func TestSearch(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	add := func(msg int, title string, year, season, ep, last int, name string) {
		t.Helper()
		_, _, err := s.AddRelease(ctx, NewRelease{ChatID: 1, MessageID: msg, FileName: name,
			Title: title, Year: year, Season: season, Episode: ep, EpisodeLast: last})
		if err != nil {
			t.Fatal(err)
		}
	}
	add(1, "Kombuseevi", 2025, 0, 0, 0, "Kombuseevi_2025_1080p_AMZN_WEB_DL.mkv")
	add(2, "Silo", 0, 1, 1, 0, "Silo.S01E01.1080p.mkv")
	add(3, "Silo", 0, 2, 3, 5, "Silo.S02E03-E05.1080p.mkv")
	add(4, "The Girlfriend", 2025, 0, 0, 0, "[MS] The Girlfriend (2025) Malayalam.mkv")

	cases := []struct {
		name string
		q    Query
		want []int64 // release ids, in order
	}{
		{"exact", Query{Text: "kombuseevi"}, []int64{1}},
		{"one letter missing", Query{Text: "kombusevi"}, []int64{1}},
		{"season filter", Query{Text: "silo", Season: 2}, []int64{3}},
		{"episode inside a multi-episode file", Query{Text: "silo", Season: 2, Episode: 4}, []int64{3}},
		{"year filter", Query{Text: "girlfriend", Year: 2024}, nil},
		{"unrelated", Query{Text: "avatar"}, nil},
		{"too short to search", Query{Text: "ab"}, nil},
	}
	for _, c := range cases {
		hits := must(s.Search(ctx, c.q))(t)
		var got []int64
		for _, h := range hits {
			got = append(got, h.ReleaseID)
		}
		if len(got) != len(c.want) || (len(got) > 0 && got[0] != c.want[0]) {
			t.Errorf("%s: got %v, want %v", c.name, got, c.want)
		}
	}
}

func must2[A, B any](a A, b B, err error) func(*testing.T) (A, B) {
	return func(t *testing.T) (A, B) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
		return a, b
	}
}

func TestReleaseFileAndSourceGone(t *testing.T) {
	ctx := context.Background()
	s, _ := open(t)
	if err := s.SaveChannel(ctx, Channel{ID: 7, AccessHash: 99, Title: "Movies"}); err != nil {
		t.Fatal(err)
	}
	id, _, err := s.AddRelease(ctx, NewRelease{ChatID: 7, MessageID: 1, DocumentID: 555, FileName: "A.mkv", Size: 10, Title: "A", Kind: "movie", ParsedFrom: "name"})
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.AddRelease(ctx, NewRelease{ChatID: 8, MessageID: 2, DocumentID: 555, FileName: "A.mkv", Size: 10, Title: "A", Kind: "movie", ParsedFrom: "name"}); err != nil {
		t.Fatal(err)
	}
	r, err := s.ReleaseFile(ctx, id)
	if err != nil {
		t.Fatal(err)
	}
	if r.FileName != "A.mkv" || len(r.Locations) != 2 {
		t.Fatalf("release %+v", r)
	}
	for _, l := range r.Locations {
		if l.ChatID == 7 && (l.AccessHash != 99 || l.FileUniqueID != "555") {
			t.Errorf("location %+v", l)
		}
	}
	if err := s.SourceGone(ctx, 7, 1); err != nil {
		t.Fatal(err)
	}
	if r, _ := s.ReleaseFile(ctx, id); len(r.Locations) != 1 || r.Locations[0].ChatID != 8 {
		t.Fatalf("after gone %+v", r.Locations)
	}
	if _, err := s.ReleaseFile(ctx, 999); !errors.Is(err, ErrNotFound) {
		t.Fatalf("missing release: %v", err)
	}
}

func TestPasswordsAndPrompts(t *testing.T) {
	ctx := context.Background()
	s, clk := open(t)
	for _, p := range []string{"old", "new", "old"} {
		if err := s.RememberPassword(ctx, p); err != nil {
			t.Fatal(err)
		}
		clk.t = clk.t.Add(time.Second)
	}
	if got, err := s.Passwords(ctx, 5); err != nil || len(got) != 2 || got[0] != "old" {
		t.Fatalf("%v %v", got, err)
	}
	if err := s.Ask(ctx, 7, 42, Prompt{Kind: "password", Payload: `{"x":1}`}); err != nil {
		t.Fatal(err)
	}
	if _, ok, _ := s.Answered(ctx, 7, 43); ok {
		t.Fatal("another message answered the question")
	}
	p, ok, err := s.Answered(ctx, 7, 42)
	if err != nil || !ok || p.Payload != `{"x":1}` {
		t.Fatalf("%+v %v %v", p, ok, err)
	}
	if _, ok, _ := s.Answered(ctx, 7, 42); ok {
		t.Fatal("a question was answered twice")
	}
}

func TestChannelOverviewAndFiles(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	must(0, s.SaveChannel(ctx, Channel{ID: 7, AccessHash: 1, Title: "Tamil HQ"}))(t)
	must(0, s.SaveChannel(ctx, Channel{ID: 8, AccessHash: 1, Title: "Unused"}))(t)
	must(0, s.SetIndexed(ctx, 7, true))(t)
	must(0, s.SeenMessage(ctx, 7, 1000))(t)
	must(0, s.SetBackfillCursor(ctx, 7, 250, false))(t)
	posted := time.Unix(1_700_000_000, 0)
	for i := 1; i <= 5; i++ {
		must2(s.AddRelease(ctx, NewRelease{ChatID: 7, MessageID: 900 + i, DocumentID: int64(i), PostedAt: posted.Add(time.Duration(i) * time.Hour),
			FileName: "Silo.S02E0" + string(rune('0'+i)) + ".mkv", Kind: "episode", Title: "Silo", Season: 2, Episode: i,
			Languages: []string{"en", "ta"}}))(t)
	}

	list := must(s.Channels(ctx))(t)
	if len(list) != 1 || list[0].ID != 7 || list[0].Releases != 5 || !list[0].LastPostedAt.Equal(posted.Add(5*time.Hour)) {
		t.Fatalf("channels (8 has no role and no files, so it is left out): %+v", list)
	}
	if got := list[0].BackfillShare(); got != 0.75 {
		t.Errorf("backfill share: %v", got)
	}

	page := must(s.ChannelFiles(ctx, 7, 0, 2))(t)
	if len(page) != 2 || page[0].Episode != 5 || page[1].Episode != 4 || page[0].Places[0].MessageID != 905 ||
		len(page[0].Languages) != 2 || !page[0].PostedAt.Equal(posted.Add(5*time.Hour)) {
		t.Fatalf("first page, newest first: %+v", page)
	}
	next := must(s.ChannelFiles(ctx, 7, page[1].Places[0].MessageID, 10))(t)
	if len(next) != 3 || next[0].Episode != 3 || next[2].Episode != 1 {
		t.Fatalf("next page: %+v", next)
	}
}

func TestTitles(t *testing.T) {
	s, _ := open(t)
	ctx := context.Background()
	posted := time.Unix(1_700_000_000, 0)
	msg := 0
	add := func(chat int64, doc int64, name, title string, year, season, ep, last int, res string) int64 {
		msg++
		id, _ := must2(s.AddRelease(ctx, NewRelease{ChatID: chat, MessageID: msg, DocumentID: doc, PostedAt: posted.Add(time.Duration(msg) * time.Minute),
			FileName: name, Title: title, Year: year, Season: season, Episode: ep, EpisodeLast: last, Resolution: res, Languages: []string{"ml"}}))(t)
		return id
	}
	add(1, 1, "Thudarum.2025.1080p.mkv", "Thudarum", 2025, 0, 0, 0, "1080p")
	add(2, 1, "Thudarum.2025.1080p.mkv", "Thudarum", 2025, 0, 0, 0, "1080p") // the same file elsewhere
	add(1, 2, "THUDARUM 720p.mkv", "THUDARUM", 0, 0, 0, 0, "720p")           // no year: joins 2025
	add(1, 3, "Drishyam.2013.mkv", "Drishyam", 2013, 0, 0, 0, "720p")
	add(1, 4, "Drishyam.2021.mkv", "Drishyam", 2021, 0, 0, 0, "1080p")
	add(1, 5, "Drishyam.mkv", "Drishyam", 0, 0, 0, 0, "") // two years: stays apart
	dark1 := add(1, 6, "Dark.S01E01.mkv", "Dark", 2017, 1, 1, 0, "1080p")
	add(1, 7, "Dark.S01E01-E03.mkv", "Dark", 2017, 1, 1, 3, "720p")

	list, total := must2(s.Titles(ctx, TitleQuery{}))(t)
	got := map[string]TitleSummary{}
	for _, ti := range list {
		got[fmt.Sprintf("%s %d", ti.Key, ti.Year)] = ti
	}
	if total != 5 || len(got) != 5 {
		t.Fatalf("titles: %d %+v", total, list)
	}
	if th := got["thudarum 2025"]; th.Files != 2 || th.Channels != 2 || th.Series ||
		fmt.Sprint(th.Resolutions) != "[1080p 720p]" {
		t.Errorf("thudarum: %+v", th)
	}
	if _, ok := got["drishyam 0"]; !ok {
		t.Error("drishyam with no year should stay apart from its two years")
	}
	if d := got["dark 2017"]; !d.Series || d.Files != 2 {
		t.Errorf("dark: %+v", d)
	}
	if list[0].Key != "dark" {
		t.Errorf("newest first: %s", list[0].Key)
	}

	if list, total := must2(s.Titles(ctx, TitleQuery{Text: "drish", Limit: 2}))(t); total != 3 || len(list) != 2 {
		t.Errorf("filter and limit: %d %+v", total, list)
	}
	if files := must(s.TitleFiles(ctx, "thudarum", 0))(t); len(files) != 2 || len(files[0].Places) != 2 {
		t.Errorf("year 0 of a one-year title is that year: %+v", files)
	}
	if files := must(s.TitleFiles(ctx, "drishyam", 2021))(t); len(files) != 1 {
		t.Errorf("drishyam 2021: %+v", files)
	}

	must(0, s.MarkFetched(ctx, dark1))(t)
	for _, h := range must(s.TitleFiles(ctx, "dark", 2017))(t) {
		if h.Fetched != (h.ReleaseID == dark1) {
			t.Errorf("fetched: %+v", h)
		}
	}
}
