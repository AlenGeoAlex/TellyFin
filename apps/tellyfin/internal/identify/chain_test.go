package identify

import (
	"context"
	"errors"
	"testing"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/metadata"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/parse"
)

type fakeParser map[string]parse.Result

func (f fakeParser) Parse(_ context.Context, name, _ string) (parse.Result, error) {
	return f[name], nil
}

type fakeProvider struct {
	found   []media.Title
	byID    map[int64]media.Title
	queries []metadata.Query
}

func (*fakeProvider) Name() string             { return "fake" }
func (*fakeProvider) Supports(media.Kind) bool { return true }
func (p *fakeProvider) Search(_ context.Context, q metadata.Query) ([]media.Title, error) {
	p.queries = append(p.queries, q)
	return p.found, nil
}
func (p *fakeProvider) Lookup(_ context.Context, _ media.Kind, ids media.IDs) (*media.Title, error) {
	if t, ok := p.byID[ids.TMDB]; ok {
		return &t, nil
	}
	return nil, metadata.ErrNotFound
}

var names = fakeParser{
	"Dark.S01E03.1080p.mkv": {Kind: "episode", Title: "Dark", Season: 1, Episodes: []int{3}, Resolution: "1080p"},
	"Aasai.1995.Tamil.mkv":  {Kind: "movie", Title: "Aasai", Year: 1995, Languages: []string{"ta"}},
	"Dark.Complete.S01.mkv": {Kind: "episode", Title: "Dark", Season: 1},
	"video_2024_01_01.mp4":  {Kind: "movie"},
	"The.Matrix.1999.mkv":   {Kind: "movie", Title: "The Matrix", Year: 1999},
}

func TestSearchTakesAClearMatch(t *testing.T) {
	p := &fakeProvider{found: []media.Title{
		{Kind: media.KindSeries, Name: "Darker", Year: 2017, IDs: media.IDs{TMDB: 1}},
		{Kind: media.KindSeries, Name: "Dark", Year: 2017, IDs: media.IDs{TMDB: 70523}, Language: "de"},
	}}
	c := NewChain(Parser{names}, Explicit{p}, Search{p})
	id, err := c.Identify(context.Background(), media.Release{FileName: "Dark.S01E03.1080p.mkv"}, Hints{})
	if err != nil {
		t.Fatal(err)
	}
	if id.Title.IDs.TMDB != 70523 || id.By != "search" || len(id.Episodes) != 1 || id.Episodes[0] != (media.EpisodeNumber{Season: 1, Episode: 3}) {
		t.Fatalf("%+v", id)
	}
	if id.Release.Quality.Resolution != "1080p" || p.queries[0].Kind != media.KindSeries {
		t.Fatalf("quality %+v, query %+v", id.Release.Quality, p.queries)
	}
}

func TestUnclearSearchAsksWithCandidates(t *testing.T) {
	p := &fakeProvider{found: []media.Title{{Name: "Aasai Aasaiyai", Year: 2003, IDs: media.IDs{TMDB: 1}}, {Name: "Aasai", Year: 2010, IDs: media.IDs{TMDB: 2}}}}
	c := NewChain(Parser{names}, Explicit{p}, Search{p})
	_, err := c.Identify(context.Background(), media.Release{FileName: "Aasai.1995.Tamil.mkv"}, Hints{})
	var unsure *NeedsInputError
	if !errors.As(err, &unsure) || len(unsure.Guess.Candidates) != 2 {
		t.Fatalf("%v", err) // "Aasai" from 2010 is 15 years off: another film
	}
}

func TestLinkWinsOverTheName(t *testing.T) {
	p := &fakeProvider{byID: map[int64]media.Title{603: {Kind: media.KindMovie, Name: "The Matrix", Year: 1999, IDs: media.IDs{TMDB: 603}}}}
	c := NewChain(Parser{names}, Explicit{p}, Search{p})
	id, err := c.Identify(context.Background(), media.Release{FileName: "video_2024_01_01.mp4"}, Hints{IDs: media.IDs{TMDB: 603}, Kind: media.KindMovie})
	if err != nil || id.Title.Name != "The Matrix" || id.By != "link" || len(p.queries) != 0 {
		t.Fatalf("%+v %v (searched %v)", id, err, p.queries)
	}
}

func TestAShowNeedsAnEpisode(t *testing.T) {
	c := NewChain(Parser{names}, NameOnly{})
	_, err := c.Identify(context.Background(), media.Release{FileName: "Dark.Complete.S01.mkv"}, Hints{})
	var unsure *NeedsInputError
	if !errors.As(err, &unsure) {
		t.Fatalf("%v", err)
	}
}

func TestNameOnly(t *testing.T) {
	c := NewChain(Parser{names}, NameOnly{})
	id, err := c.Identify(context.Background(), media.Release{FileName: "Aasai.1995.Tamil.mkv"}, Hints{})
	if err != nil || id.Title.Name != "Aasai" || id.Title.Year != 1995 || id.Title.Language != "ta" {
		t.Fatalf("%+v %v", id, err)
	}
	_, err = c.Identify(context.Background(), media.Release{FileName: "video_2024_01_01.mp4"}, Hints{})
	var unsure *NeedsInputError
	if !errors.As(err, &unsure) {
		t.Fatalf("a name without a title was filed: %v", err)
	}
}

func TestParseLinkAndNormalize(t *testing.T) {
	for text, want := range map[string]media.IDs{
		"https://www.themoviedb.org/tv/1399-game-of-thrones": {TMDB: 1399},
		"it's https://www.imdb.com/title/tt0133093/":         {IMDB: "tt0133093"},
		"tt0133093": {IMDB: "tt0133093"},
	} {
		if ids, _, ok := ParseLink(text); !ok || ids != want {
			t.Errorf("%q: %+v", text, ids)
		}
	}
	if _, kind, _ := ParseLink("themoviedb.org/tv/1399"); kind != media.KindSeries {
		t.Errorf("kind %q", kind)
	}
	if _, _, ok := ParseLink("pwd 1234"); ok {
		t.Error("found a link in a password")
	}
	if Normalize("The Lord of the Rings: Fellowship & Co.") != "lord of the rings fellowship and co" {
		t.Error(Normalize("The Lord of the Rings: Fellowship & Co."))
	}
}
