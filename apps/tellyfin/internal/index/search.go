package index

import (
	"cmp"
	"context"
	"fmt"
	"slices"
	"strconv"
	"strings"

	"github.com/spf13/cobra"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/store"
)

const (
	maxTitles   = 6  // groups shown in one answer
	maxPerTitle = 8  // files shown per group
	maxHits     = 80 // files fetched before grouping
)

// searchCommand answers /search from the index. The query is read by the same parser as
// file names, so "silo s2", "silo s02e04" and "kombuseevi 2025" become filters.
type searchCommand struct{ ix *Indexer }

func (c searchCommand) cobra() *cobra.Command {
	return &cobra.Command{
		Use:     "search <title> [year] [s2 | s2e4]",
		Short:   "Find files in the indexed channels",
		Example: "/search silo s2e4\n/search kombuseevi 2025",
		Args:    cobra.MinimumNArgs(1),
		// The query is free text: "-" starts no option ("/search -ve 2024" is a title).
		DisableFlagParsing: true,
		RunE:               answer(c.run),
	}
}

func (c searchCommand) run(ctx context.Context, args []string) (string, error) {
	text := strings.Join(args, " ")
	hits, err := c.ix.Find(ctx, text, maxHits)
	if err != nil {
		return "", err
	}
	if len(hits) == 0 {
		return fmt.Sprintf("🔎 Nothing indexed matches %q.", text), nil
	}
	return formatHits(text, hits), nil
}

// Find searches the index for text. The text is read by the same parser as file names, so
// "silo s2", "silo s02e04" and "kombuseevi 2025" become filters.
func (ix *Indexer) Find(ctx context.Context, text string, limit int) ([]store.Hit, error) {
	q := store.Query{Text: text, Limit: limit}
	if r, err := ix.parser.Parse(ctx, text, ""); err == nil && r.Title != "" {
		q.Text, q.Year, q.Season = r.Title, r.Year, r.Season
		if len(r.Episodes) > 0 {
			q.Episode = r.Episodes[0]
		}
	}
	return ix.store.Search(ctx, q)
}

// group is the files of one title (and year), in the order search ranked them.
type group struct {
	title string
	year  int
	hits  []store.Hit
}

func formatHits(query string, hits []store.Hit) string {
	var groups []*group
	byKey := map[string]*group{}
	for _, h := range hits {
		key := fmt.Sprintf("%s|%d", strings.ToLower(h.Title), h.Year)
		g := byKey[key]
		if g == nil {
			g = &group{title: h.Title, year: h.Year}
			byKey[key] = g
			groups = append(groups, g)
		}
		g.hits = append(g.hits, h)
	}

	for _, g := range groups { // best copies first: higher resolution, then bigger file
		slices.SortStableFunc(g.hits, func(a, b store.Hit) int {
			if c := cmp.Compare(resolutionRank(b.Resolution), resolutionRank(a.Resolution)); c != 0 {
				return c
			}
			return cmp.Compare(b.Size, a.Size)
		})
	}

	var b strings.Builder
	fmt.Fprintf(&b, "🔎 %s: %s\n", query, plural(len(hits), "file"))
	for i, g := range groups {
		if i == maxTitles {
			fmt.Fprintf(&b, "\n…and %d more titles. Add a year or season to narrow it.", len(groups)-maxTitles)
			break
		}
		b.WriteString("\n" + heading(g) + "\n")
		for j, h := range g.hits {
			if j == maxPerTitle {
				fmt.Fprintf(&b, "   …%d more\n", len(g.hits)-maxPerTitle)
				break
			}
			b.WriteString(line(h) + "\n")
		}
	}
	return strings.TrimRight(b.String(), "\n")
}

func heading(g *group) string {
	title := g.title
	if title == "" {
		title = "(no title)"
	}
	if g.year != 0 {
		title += fmt.Sprintf(" (%d)", g.year)
	}
	return "🎬 " + title
}

// line is one file: "#12  S02E04 · 1080p · Web · H.265 · ta · 1.9 GB · Tamil HQ (+2)".
func line(h store.Hit) string {
	var parts []string
	if ep := episodeLabel(h); ep != "" {
		parts = append(parts, ep)
	}
	for _, v := range []string{h.Resolution, h.Source, h.Codec, strings.Join(h.Languages, "+")} {
		if v != "" {
			parts = append(parts, v)
		}
	}
	parts = append(parts, humanSize(h.Size))
	if len(h.Places) > 0 {
		where := h.Places[0].Channel
		if where == "" {
			where = "a chat"
		}
		if n := len(h.Places) - 1; n > 0 {
			where += fmt.Sprintf(" (+%d)", n)
		}
		parts = append(parts, where)
	}
	return fmt.Sprintf("  #%d  %s", h.ReleaseID, strings.Join(parts, " · "))
}

func episodeLabel(h store.Hit) string {
	switch {
	case h.Episode != 0 && h.EpisodeLast != 0:
		return fmt.Sprintf("S%02dE%02d–E%02d", h.Season, h.Episode, h.EpisodeLast)
	case h.Episode != 0:
		return fmt.Sprintf("S%02dE%02d", h.Season, h.Episode)
	case h.Season != 0:
		return fmt.Sprintf("S%02d", h.Season)
	}
	return ""
}

// resolutionRank orders "2160p" > "1080p" > "720p" > ...; unknown is last.
func resolutionRank(r string) int {
	n, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimSuffix(r, "p"), "i"))
	return n
}

func plural(n int, word string) string {
	if n == 1 {
		return "1 " + word
	}
	return fmt.Sprintf("%d %ss", n, word)
}

func humanSize(n int64) string {
	switch {
	case n >= 1<<30:
		return fmt.Sprintf("%.1f GB", float64(n)/(1<<30))
	case n >= 1<<20:
		return fmt.Sprintf("%d MB", n>>20)
	}
	return fmt.Sprintf("%d KB", n>>10)
}
