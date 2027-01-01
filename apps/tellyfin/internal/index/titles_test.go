package index

import (
	"fmt"
	"testing"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/store"
)

func TestPick(t *testing.T) {
	f := func(id int64, ep, last int, res, lang string, size int64, fetched bool) store.Hit {
		return store.Hit{ReleaseID: id, Season: 1, Episode: ep, EpisodeLast: last, Resolution: res, Languages: []string{lang},
			Size: size, Fetched: fetched, Places: []store.Place{{}}}
	}
	pack := f(10, 1, 4, "1080p", "ml", 8000, false)
	seasons := []Season{{Number: 1, Episodes: []Episode{
		{Number: 1, Files: []store.Hit{f(1, 1, 0, "720p", "ml", 500, false), f(2, 1, 0, "1080p", "hi", 900, false), pack}},
		{Number: 2, Files: []store.Hit{f(3, 2, 0, "1080p", "ml", 1000, true), pack}}, // have it
		{Number: 3, Files: []store.Hit{pack}},
		{Number: 4, Files: []store.Hit{pack, f(4, 4, 0, "480p", "ml", 300, false)}},
		{Number: 5, Files: []store.Hit{f(5, 5, 0, "720p", "ta", 700, false)}},
	}}}

	ids := func(cs []Choice) (out []int64) {
		for _, c := range cs {
			out = append(out, c.File.ReleaseID)
		}
		return out
	}
	// 1080p Malayalam: E01's single files miss one or the other, so the pack (1080p, ml) wins
	// and brings E03 and E04 too; E02 is had; E05 has only 720p Tamil, the best there is.
	plan := Pick(seasons, Prefs{Resolution: "1080p", Language: "ml"})
	if got := ids(plan); len(got) != 2 || got[0] != 10 || got[1] != 5 {
		t.Fatalf("1080p ml: %v %+v", got, plan)
	}
	if !plan[0].Matches || plan[1].Matches || fmt.Sprint(plan[0].Episodes) != "[1 3 4]" { // E02 is had
		t.Errorf("matches and episodes: %+v", plan)
	}

	// 720p: E01 has a single 720p file, taken over the pack; E03 then needs the pack, which
	// covers E04 as well (E01 is already chosen).
	plan = Pick(seasons, Prefs{Resolution: "720p"})
	if got := ids(plan); len(got) != 3 || got[0] != 1 || got[1] != 10 || got[2] != 5 {
		t.Fatalf("720p: %v", got)
	}
	if eps := plan[1].Episodes; len(eps) != 2 || eps[0] != 3 || eps[1] != 4 {
		t.Errorf("the pack brings E03 and E04: %v", eps)
	}

	// No preference: the highest resolution, a single episode before a pack of the same.
	if got := ids(Pick(seasons, Prefs{})); got[0] != 2 {
		t.Errorf("best there is: %v", got)
	}
}
