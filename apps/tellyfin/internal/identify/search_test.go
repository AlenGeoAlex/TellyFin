package identify

import (
	"context"
	"errors"
	"testing"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/metadata"
)

// searcher answers every query with the same results, and knows alternative titles.
type searcher struct {
	results []media.Title
	alt     map[int64][]string
	queries []metadata.Query
}

func (*searcher) Name() string             { return "fake" }
func (*searcher) Supports(media.Kind) bool { return true }
func (s *searcher) Search(_ context.Context, q metadata.Query) ([]media.Title, error) {
	s.queries = append(s.queries, q)
	return s.results, nil
}
func (*searcher) Lookup(context.Context, media.Kind, media.IDs) (*media.Title, error) {
	return nil, metadata.ErrNotFound
}
func (s *searcher) AlternateTitles(_ context.Context, t media.Title) ([]string, error) {
	return s.alt[t.IDs.TMDB], nil
}

func title(id int64, name string, year int) media.Title {
	return media.Title{Kind: media.KindMovie, IDs: media.IDs{TMDB: id}, Name: name, Year: year}
}

func TestScoring(t *testing.T) {
	ctx := context.Background()
	for _, c := range []struct {
		name    string
		text    string
		year    int
		results []media.Title
		alt     map[int64][]string
		want    int64 // 0: not sure, ask
	}{
		{"exact beats a close name ranked first", "Dark", 2017,
			[]media.Title{title(1, "Darker", 2017), title(2, "Dark", 2017)}, nil, 2},
		{"a year one off is fine", "Premam", 2016, []media.Title{title(3, "Premam", 2015)}, nil, 3},
		{"the same name far off in years is another film", "Aasai", 1995, []media.Title{title(4, "Aasai", 2010)}, nil, 0},
		{"two films of one name and no year: ask", "Kadhal", 0,
			[]media.Title{title(5, "Kadhal", 2004), title(6, "Kadhal", 1990)}, nil, 0},
		{"the year tells them apart", "Kadhal", 1990,
			[]media.Title{title(5, "Kadhal", 2004), title(6, "Kadhal", 1990)}, nil, 6},
		{"an alternative title", "Manjummel Boys", 2024,
			[]media.Title{title(7, "Manjummal Boys Malayalam", 2024), title(8, "Boys", 2024)},
			map[int64][]string{7: {"Manjummel Boys"}}, 7},
		{"a misspelling with the right year", "Avengers Endgme", 2019, []media.Title{title(9, "Avengers: Endgame", 2019)}, nil, 9},
	} {
		s := &searcher{results: c.results, alt: c.alt}
		g := Guess{TitleText: c.text, Year: c.year, Kind: media.KindMovie}
		if err := (Search{s}).Apply(ctx, media.Release{}, Hints{}, &g); err != nil {
			t.Fatal(err)
		}
		var got int64
		if g.Title != nil {
			got = g.Title.IDs.TMDB
		}
		if got != c.want {
			found, _ := Find(ctx, s, c.text, c.year, media.KindMovie)
			t.Errorf("%s: took %d, want %d (scores %+v)", c.name, got, c.want, found)
		}
		if c.want == 0 && len(g.Candidates) == 0 {
			t.Errorf("%s: asked without candidates", c.name)
		}
	}
	s := &searcher{}
	_, _ = Find(ctx, s, "Dark", 2017, media.KindSeries)
	if len(s.queries) != 2 || s.queries[1].Year != 0 {
		t.Errorf("should search with and without the year: %+v", s.queries)
	}
}

// memAliases is the alias table in memory.
type memAliases struct {
	names   map[string][]media.Title
	learned []string
}

func (m *memAliases) FindAlias(_ context.Context, name string, kind media.Kind) ([]media.Title, error) {
	var out []media.Title
	for _, t := range m.names[name] {
		if t.Kind == kind {
			out = append(out, t)
		}
	}
	return out, nil
}
func (m *memAliases) Learn(_ context.Context, name string, t media.Title, source string) error {
	m.names[name] = append(m.names[name], t)
	m.learned = append(m.learned, name+"="+source)
	return nil
}
func (m *memAliases) AliasesOf(_ context.Context, t media.Title) ([]string, error) {
	var out []string
	for n, ts := range m.names {
		for _, o := range ts {
			if o.IDs == t.IDs {
				out = append(out, n)
			}
		}
	}
	return out, nil
}

func TestAliasesAreLearnedAndUsed(t *testing.T) {
	ctx := context.Background()
	darkShow := media.Title{Kind: media.KindSeries, Name: "Dark", Year: 2017, IDs: media.IDs{TMDB: 70523}}
	s := &searcher{results: []media.Title{darkShow}}
	a := &memAliases{names: map[string][]media.Title{}}
	c := NewChain(Parser{names}, Alias{a}, Search{s}).Learning(a)

	if _, err := c.Identify(ctx, media.Release{FileName: "Dark.S01E03.1080p.mkv"}, Hints{}); err != nil {
		t.Fatal(err)
	}
	if len(a.learned) != 1 || a.learned[0] != "dark=tmdb" {
		t.Fatalf("learned %v", a.learned)
	}
	searches := len(s.queries)
	id, err := c.Identify(ctx, media.Release{FileName: "Dark.S01E03.1080p.mkv"}, Hints{})
	if err != nil || id.By != "alias" || len(s.queries) != searches {
		t.Fatalf("%+v %v; searched again: %d", id, err, len(s.queries)-searches)
	}
}

func TestGroupStep(t *testing.T) {
	ctx := context.Background()
	darkShow := media.Title{Kind: media.KindSeries, Name: "Dark", Year: 2017, IDs: media.IDs{TMDB: 70523}}
	a := &memAliases{names: map[string][]media.Title{"dunkel": {darkShow}}}
	p := fakeParser{
		"Dark.S01E03.mkv":   {Kind: "episode", Title: "Dark", Season: 1, Episodes: []int{3}},
		"Dunkel.S01E04.mkv": {Kind: "episode", Title: "Dunkel", Season: 1, Episodes: []int{4}},
		"Ep 05.mkv":         {Kind: "episode", Episodes: []int{5}},
		"Silo.S01E01.mkv":   {Kind: "episode", Title: "Silo", Season: 1, Episodes: []int{1}},
	}
	c := NewChain(Parser{p}, Group{a}, NameOnly{})
	h := Hints{Group: &darkShow}
	for _, name := range []string{"Dark.S01E03.mkv", "Dunkel.S01E04.mkv", "Ep 05.mkv"} {
		id, err := c.Identify(ctx, media.Release{FileName: name}, h)
		if err != nil || id.Title.IDs.TMDB != 70523 || id.By != "group" {
			t.Fatalf("%s: %+v %v", name, id, err)
		}
	}
	_, err := c.Identify(ctx, media.Release{FileName: "Silo.S01E01.mkv"}, h)
	var mismatch *MismatchError
	if !errors.As(err, &mismatch) || mismatch.Looks != "Silo" {
		t.Fatalf("another show was added: %v", err)
	}
	h.GroupConfirmed = true
	if id, err := c.Identify(ctx, media.Release{FileName: "Silo.S01E01.mkv"}, h); err != nil || id.Title.Name != "Dark" {
		t.Fatalf("confirmed: %+v %v", id, err)
	}
}
