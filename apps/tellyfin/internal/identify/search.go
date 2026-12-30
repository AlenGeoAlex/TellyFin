package identify

import (
	"cmp"
	"context"
	"slices"
	"strings"

	"github.com/adrg/strutil"
	"github.com/adrg/strutil/metrics"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/metadata"
)

// Search looks the parsed title up on TMDB and scores what it finds. It takes the best
// candidate only when it is confident (Confident) and clearly ahead of the next (Margin);
// anything less clear is left for you to answer, with the best candidates offered.
type Search struct{ Provider metadata.Provider }

func (Search) Name() string { return "search" }

const (
	candidates = 5    // offered when asking
	Margin     = 0.08 // how far the best must be ahead of the second
	altTitles  = 3    // candidates whose alternative titles are fetched when no name is close
)

func (s Search) Apply(ctx context.Context, _ media.Release, _ Hints, g *Guess) error {
	if g.Title != nil || g.TitleText == "" {
		return nil
	}
	found, err := Find(ctx, s.Provider, g.TitleText, g.Year, g.Kind)
	if err != nil {
		return err
	}
	if t, ok := Pick(found); ok {
		g.Title, g.Confidence, g.By = &t, found[0].Score, "search"
		return nil
	}
	for _, c := range found[:min(len(found), candidates)] {
		g.Candidates = append(g.Candidates, c.Title)
	}
	return nil
}

// Pick returns the best of found when it is clear enough to take without asking.
func Pick(found []Scored) (media.Title, bool) {
	if len(found) == 0 || !confident(found) {
		return media.Title{}, false
	}
	return found[0].Title, true
}

func confident(found []Scored) bool {
	return found[0].Score >= Confident && (len(found) == 1 || found[0].Score-found[1].Score >= Margin)
}

// Scored is a search result and how well it fits.
type Scored struct {
	Title media.Title
	Score float64 // 0..1
}

// Find searches for text twice, with the year and without it (a release's year is often
// off by one, or the year of a later season), and returns the results scored, best first.
// When no result's title is close, the top few's alternative titles are fetched and
// scored too: regional films are often named by one of those.
func Find(ctx context.Context, p metadata.Provider, text string, year int, kind media.Kind) ([]Scored, error) {
	queries := []metadata.Query{{Text: text, Year: year, Kind: kind}}
	if year != 0 {
		queries = append(queries, metadata.Query{Text: text, Kind: kind})
	}
	var out []Scored
	seen := map[int64]bool{}
	for _, q := range queries {
		res, err := p.Search(ctx, q)
		if err != nil {
			return nil, err
		}
		for rank, t := range res {
			if t.IDs.TMDB != 0 && seen[t.IDs.TMDB] { // the same title from the second query
				continue
			}
			seen[t.IDs.TMDB] = true
			out = append(out, Scored{Title: t, Score: score(text, year, t, rank)})
		}
	}
	sortScored(out)

	alt, ok := p.(metadata.AlternateTitles)
	if ok && len(out) > 0 && similarity(text, out[0].Title) < 0.9 {
		for i := range out[:min(len(out), altTitles)] {
			names, err := alt.AlternateTitles(ctx, out[i].Title)
			if err != nil {
				return nil, err
			}
			out[i].Title.AlternateName = names
			out[i].Score = score(text, year, out[i].Title, i)
		}
		sortScored(out)
	}
	return out, nil
}

func sortScored(s []Scored) {
	slices.SortStableFunc(s, func(a, b Scored) int { return cmp.Compare(b.Score, a.Score) })
}

// score weighs how alike the names are (most), whether the year fits, and TMDB's own
// order (a little, to break ties toward the better known title):
//
//	exact title, same year            ≥ 0.9
//	exact title, no year in the name  ≈ 0.88
//	exact title, year far off         ≤ 0.75 (another film of the same name: asked)
func score(text string, year int, t media.Title, rank int) float64 {
	ys := 0.5 // a year unknown on either side neither helps nor hurts
	if year != 0 && t.Year != 0 {
		switch d := year - t.Year; {
		case d == 0:
			ys = 1
		case d == 1 || d == -1:
			ys = 0.8
		default:
			ys = 0
		}
	}
	rs := max(0, 1-float64(rank)/10)
	return 0.65*similarity(text, t) + 0.25*ys + 0.1*rs
}

// similarity is how alike text is to the title's closest name (its title, original title
// or an alternative one), 0..1, by edit distance on the normalized names.
func similarity(text string, t media.Title) float64 {
	want := Normalize(text)
	best := 0.0
	for _, name := range append([]string{t.Name, t.OriginalName}, t.AlternateName...) {
		if n := Normalize(name); n != "" {
			best = max(best, nameSimilarity(want, n))
		}
	}
	return best
}

var levenshtein = metrics.NewLevenshtein()

func nameSimilarity(a, b string) float64 {
	if a == b {
		return 1
	}
	return strutil.Similarity(a, b, levenshtein)
}

// SameTitle reports whether a name is plausibly one of the title's names: close by edit
// distance, or one containing the other as whole words ("Dark" in "Dark Netflix").
func SameTitle(name string, t media.Title, aliases ...string) bool {
	n := Normalize(name)
	if n == "" {
		return true // nothing to contradict
	}
	for _, other := range append(append([]string{t.Name, t.OriginalName}, t.AlternateName...), aliases...) {
		o := Normalize(other)
		if o == "" {
			continue
		}
		if nameSimilarity(n, o) >= 0.75 || strings.Contains(" "+n+" ", " "+o+" ") || strings.Contains(" "+o+" ", " "+n+" ") {
			return true
		}
	}
	return false
}
