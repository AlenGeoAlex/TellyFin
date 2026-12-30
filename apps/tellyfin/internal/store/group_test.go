package store

import (
	"context"
	"testing"
	"time"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
)

var (
	dark    = media.Title{Kind: media.KindSeries, Name: "Dark", Year: 2017, IDs: media.IDs{TMDB: 70523}}
	kadhal1 = media.Title{Kind: media.KindMovie, Name: "Kadhal", Year: 2004, IDs: media.IDs{TMDB: 1}}
	kadhal2 = media.Title{Kind: media.KindMovie, Name: "Kadhal", Year: 1990, IDs: media.IDs{TMDB: 2}}
)

func TestAliases(t *testing.T) {
	ctx := context.Background()
	s, _ := open(t)
	if err := s.Learn(ctx, "dark", dark, AliasTMDB); err != nil {
		t.Fatal(err)
	}
	if err := s.Learn(ctx, "dark", dark, AliasTMDB); err != nil { // learning twice is one alias
		t.Fatal(err)
	}
	got, err := s.FindAlias(ctx, "dark", media.KindSeries)
	if err != nil || len(got) != 1 || got[0].IDs.TMDB != 70523 || got[0].Year != 2017 {
		t.Fatalf("%+v %v", got, err)
	}
	if got, _ := s.FindAlias(ctx, "dark", media.KindMovie); len(got) != 0 {
		t.Fatalf("found a show as a movie: %+v", got)
	}

	// TMDB said "kadhal" is the 2004 film; you said it is the 1990 one: yours replaces it.
	_ = s.Learn(ctx, "kadhal", kadhal1, AliasTMDB)
	_ = s.Learn(ctx, "kadhal", kadhal2, AliasUser)
	got, _ = s.FindAlias(ctx, "kadhal", media.KindMovie)
	if len(got) != 1 || got[0].Year != 1990 {
		t.Fatalf("%+v", got)
	}
	if names, _ := s.AliasesOf(ctx, dark); len(names) != 1 || names[0] != "dark" {
		t.Fatalf("aliases of dark: %v", names)
	}
	if list, _ := s.Aliases(ctx, 10); len(list) != 2 {
		t.Fatalf("%+v", list)
	}
	if n, err := s.ForgetAlias(ctx, "kadhal"); n != 1 || err != nil {
		t.Fatalf("%d %v", n, err)
	}
}

func TestGroups(t *testing.T) {
	ctx := context.Background()
	s, clk := open(t)
	if _, ok, _ := s.LatestGroup(ctx, time.Hour); ok {
		t.Fatal("a group before any was opened")
	}
	g, err := s.OpenGroup(ctx, dark)
	if err != nil {
		t.Fatal(err)
	}
	for i, msg := range []int{10, 11} {
		n, err := s.AddToGroup(ctx, g.ID, "Dark.S01E0"+string(rune('1'+i))+".mkv", msg)
		if err != nil || n != i+1 {
			t.Fatalf("file %d numbered %d: %v", i, n, err)
		}
	}
	_ = s.GroupFileQueued(ctx, g.ID, 2, 99, 51)
	f, ok, _ := s.GroupFileByMessage(ctx, 51)
	if !ok || f.N != 2 || f.JobID != 99 {
		t.Fatalf("by receipt: %+v", f)
	}
	if f, ok, _ := s.LastGroupFile(ctx); !ok || f.N != 2 {
		t.Fatalf("last: %+v", f)
	}
	_ = s.SetGroupFile(ctx, g.ID, 2, "removed", "")
	_ = s.SetGroupFile(ctx, g.ID, 1, "in", "/media/shows/Dark/S01E01.mkv")
	if f, _, _ := s.LastGroupFile(ctx); f.N != 1 || f.Placed == "" {
		t.Fatalf("last still in: %+v", f)
	}
	if title, err := s.GroupTitle(ctx, g.ID); err != nil || title.Name != "Dark" {
		t.Fatalf("%+v %v", title, err)
	}

	latest, ok, _ := s.LatestGroup(ctx, 30*time.Minute)
	if !ok || latest.Closed || latest.Title.IDs.TMDB != 70523 {
		t.Fatalf("%+v", latest)
	}
	clk.t = clk.t.Add(31 * time.Minute)
	if latest, _, _ := s.LatestGroup(ctx, 30*time.Minute); !latest.Closed {
		t.Fatal("an idle group stayed open")
	}
	g2, _ := s.OpenGroup(ctx, dark) // the same show again is one media row
	if g2.Title.ID != g.Title.ID || g2.ID == g.ID {
		t.Fatalf("%+v %+v", g, g2)
	}
	_ = s.CloseGroup(ctx)
	if latest, _, _ := s.LatestGroup(ctx, time.Hour); !latest.Closed {
		t.Fatal("closed group open")
	}
}
