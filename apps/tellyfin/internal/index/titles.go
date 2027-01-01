package index

import (
	"cmp"
	"context"
	"slices"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/store"
)

// Title is everything indexed for one title: its versions as a movie, or its seasons.
type Title struct {
	store.TitleSummary
	Movie   []store.Hit // files with no season or episode, best first
	Seasons []Season
}

// Season is a season's episodes. Episode 0 holds files that are the whole season with no
// episode numbers in their names.
type Season struct {
	Number   int
	Episodes []Episode
}

// Episode is one episode and every file that has it; a pack (E01–E08) is in each of its episodes.
type Episode struct {
	Number int
	Files  []store.Hit // best first
}

// Have reports whether any file of the episode was downloaded.
func (e Episode) Have() bool {
	return slices.ContainsFunc(e.Files, func(h store.Hit) bool { return h.Fetched })
}

// Titles lists the index's titles, as the store groups them.
func (ix *Indexer) Titles(ctx context.Context, q store.TitleQuery) ([]store.TitleSummary, int, error) {
	return ix.store.Titles(ctx, q)
}

// Title gathers one title's files into a movie's versions or a show's episodes.
func (ix *Indexer) Title(ctx context.Context, key string, year int) (Title, error) {
	files, err := ix.store.TitleFiles(ctx, key, year)
	if err != nil {
		return Title{}, err
	}
	if len(files) == 0 {
		return Title{}, store.ErrNotFound
	}
	t := Title{TitleSummary: store.TitleSummary{Key: key, Title: files[0].Title, Year: year, Files: len(files)}}
	for _, h := range files {
		t.Year = cmp.Or(t.Year, h.Year) // year 0 asked for a title that has one year
	}
	seasons := map[int]map[int][]store.Hit{}
	for _, h := range files {
		if h.Season == 0 && h.Episode == 0 {
			t.Movie = append(t.Movie, h)
			continue
		}
		t.Series = true
		s := max(h.Season, 1) // "Ep 04" with no season: Asian dramas rarely have a second one
		if seasons[s] == nil {
			seasons[s] = map[int][]store.Hit{}
		}
		for e := h.Episode; e <= max(h.Episode, h.EpisodeLast); e++ {
			seasons[s][e] = append(seasons[s][e], h)
		}
	}
	slices.SortStableFunc(t.Movie, better(Prefs{}))
	for _, n := range sortedKeys(seasons) {
		s := Season{Number: n}
		for _, e := range sortedKeys(seasons[n]) {
			ep := Episode{Number: e, Files: seasons[n][e]}
			slices.SortStableFunc(ep.Files, better(Prefs{}))
			s.Episodes = append(s.Episodes, ep)
		}
		t.Seasons = append(t.Seasons, s)
	}
	return t, nil
}

// Prefs is what a season download prefers when an episode has several versions.
type Prefs struct {
	Resolution string // "1080p"; "" prefers the highest
	Language   string // ISO 639-1, "ml"; "" for any
}

// Choice is a file picked for a season download and the episodes it brings.
type Choice struct {
	File     store.Hit
	Season   int
	Episodes []int
	Matches  bool // has the preferred resolution and language; false when it is the best there was
}

// Pick chooses one file per episode of seasons for a download: episodes already downloaded
// are skipped, and a pack chosen for one episode covers the others it has.
func Pick(seasons []Season, p Prefs) []Choice {
	var out []Choice
	for _, s := range seasons {
		covered := map[int]bool{} // chosen, or downloaded before
		for _, ep := range s.Episodes {
			if ep.Have() {
				covered[ep.Number] = true
			}
		}
		for _, ep := range s.Episodes {
			if ep.Number == 0 || ep.Have() || covered[ep.Number] {
				continue
			}
			files := slices.Clone(ep.Files)
			slices.SortStableFunc(files, better(p))
			f := files[0]
			c := Choice{File: f, Season: s.Number, Matches: p.matches(f)}
			for e := f.Episode; e <= max(f.Episode, f.EpisodeLast); e++ {
				if !covered[e] {
					covered[e] = true
					c.Episodes = append(c.Episodes, e)
				}
			}
			out = append(out, c)
		}
		// A season with only an unnumbered whole-season file takes that.
		if !slices.ContainsFunc(out, func(c Choice) bool { return c.Season == s.Number }) && len(s.Episodes) > 0 && s.Episodes[0].Number == 0 && !s.Episodes[0].Have() {
			files := slices.Clone(s.Episodes[0].Files)
			slices.SortStableFunc(files, better(p))
			out = append(out, Choice{File: files[0], Season: s.Number, Matches: p.matches(files[0])})
		}
	}
	return out
}

func (p Prefs) matches(h store.Hit) bool {
	return (p.Resolution == "" || h.Resolution == p.Resolution) && (p.Language == "" || slices.Contains(h.Languages, p.Language))
}

// better orders files best first: the preferred resolution (else the highest), the preferred
// language, then the one posted in most places (most likely to still be there), then the smaller.
func better(p Prefs) func(a, b store.Hit) int {
	return func(a, b store.Hit) int {
		if p.Resolution != "" {
			if c := cmp.Compare(b2i(b.Resolution == p.Resolution), b2i(a.Resolution == p.Resolution)); c != 0 {
				return c
			}
		}
		if c := cmp.Compare(resolutionRank(b.Resolution), resolutionRank(a.Resolution)); c != 0 {
			return c
		}
		if p.Language != "" {
			if c := cmp.Compare(b2i(slices.Contains(b.Languages, p.Language)), b2i(slices.Contains(a.Languages, p.Language))); c != 0 {
				return c
			}
		}
		// A single episode before a pack of several, so one wanted episode isn't a whole pack.
		if c := cmp.Compare(b2i(a.EpisodeLast <= a.Episode), b2i(b.EpisodeLast <= b.Episode)); c != 0 {
			return -c
		}
		if c := cmp.Compare(len(b.Places), len(a.Places)); c != 0 {
			return c
		}
		return cmp.Compare(a.Size, b.Size)
	}
}

func b2i(b bool) int {
	if b {
		return 1
	}
	return 0
}

func sortedKeys[V any](m map[int]V) []int {
	keys := make([]int, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	slices.Sort(keys)
	return keys
}
