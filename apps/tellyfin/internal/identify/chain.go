package identify

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"unicode"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/metadata"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/parse"
)

// Confident is the confidence at which the chain stops and the title is taken.
const Confident = 0.8

// Chain runs its steps in order until one makes the guess confident.
type Chain struct {
	steps   []Step
	aliases Aliases // nil: nothing is learned
}

func NewChain(steps ...Step) *Chain { return &Chain{steps: steps} }

// Learning makes the chain remember what a parsed name turned out to be, so the next file
// with that name is matched by the Alias step without asking TMDB or you.
func (c *Chain) Learning(a Aliases) *Chain { c.aliases = a; return c }

// Identify works out what release is. It returns a *NeedsInputError when it cannot tell,
// and other errors for failures worth retrying (TMDB unreachable).
func (c *Chain) Identify(ctx context.Context, release media.Release, h Hints) (media.Identified, error) {
	g := Guess{Kind: h.Kind}
	for _, s := range c.steps {
		if err := s.Apply(ctx, release, h, &g); err != nil {
			return media.Identified{}, fmt.Errorf("%s: %w", s.Name(), err)
		}
		if g.Title != nil && g.Confidence >= Confident {
			break
		}
	}
	switch {
	case g.Title == nil || g.Confidence < Confident:
		reason := "the name gives no title"
		if g.TitleText != "" {
			reason = fmt.Sprintf("nothing on TMDB is clearly %q", g.TitleText)
		}
		return media.Identified{}, &NeedsInputError{Guess: g, Reason: reason}
	case g.Title.Kind == media.KindSeries && len(g.Episodes) == 0:
		return media.Identified{}, &NeedsInputError{Guess: g, Reason: "it is a show, but the name gives no episode number"}
	}
	c.learn(ctx, g)
	release.Quality = g.Quality
	id := media.Identified{Release: release, Title: *g.Title, Confidence: g.Confidence, By: g.By}
	if g.Title.Kind == media.KindSeries {
		id.Episodes = g.Episodes
	}
	return id, nil
}

// learn remembers the parsed name for a title you gave (a link, an answer, a group) or a
// clear TMDB match.
func (c *Chain) learn(ctx context.Context, g Guess) {
	name := Normalize(g.TitleText)
	if c.aliases == nil || name == "" || g.Title.IDs.TMDB == 0 {
		return
	}
	switch g.By {
	case "link", "group":
		_ = c.aliases.Learn(ctx, name, *g.Title, "user")
	case "search":
		_ = c.aliases.Learn(ctx, name, *g.Title, "tmdb")
	}
}

// Parser reads the file name (or its caption) with guessit: title text, year, kind,
// episodes, quality and languages. It never sets the title itself.
type Parser struct {
	P interface {
		Parse(ctx context.Context, name, caption string) (parse.Result, error)
	}
}

func (Parser) Name() string { return "parser" }

func (p Parser) Apply(ctx context.Context, release media.Release, h Hints, g *Guess) error {
	r, err := p.P.Parse(ctx, release.FileName, release.Caption)
	if err != nil {
		return err
	}
	g.TitleText, g.Year, g.Languages = r.Title, r.Year, r.Languages
	if g.Kind == "" { // a kind you stated wins
		g.Kind = media.KindMovie
		if r.Kind == "episode" {
			g.Kind = media.KindSeries
		}
	}
	season := r.Season
	if season == 0 && len(r.Episodes) > 0 {
		season = 1 // "Show E05" is the first season, as Jellyfin reads it
	}
	for _, e := range r.Episodes {
		g.Episodes = append(g.Episodes, media.EpisodeNumber{Season: season, Episode: e})
	}
	g.Quality = media.Quality{Resolution: r.Resolution, Codec: r.Codec, Source: r.Source, AudioLangs: r.Languages}
	return nil
}

// Explicit takes the title from a TMDB or IMDb link you gave, which is trusted over the name.
type Explicit struct{ Provider metadata.Provider }

func (Explicit) Name() string { return "link" }

func (e Explicit) Apply(ctx context.Context, _ media.Release, h Hints, g *Guess) error {
	if h.IDs == (media.IDs{}) {
		return nil
	}
	t, err := e.Provider.Lookup(ctx, h.Kind, h.IDs)
	if errors.Is(err, metadata.ErrNotFound) {
		return nil // asked about below, with the link's id in the guess
	}
	if err != nil {
		return err
	}
	g.Title, g.Confidence, g.By, g.Kind = t, 1, "link", t.Kind
	return nil
}

// NameOnly takes the parsed title as it is, for when there is no TMDB to ask.
type NameOnly struct{}

func (NameOnly) Name() string { return "name" }

func (NameOnly) Apply(_ context.Context, _ media.Release, _ Hints, g *Guess) error {
	if g.Title != nil || g.TitleText == "" {
		return nil
	}
	t := media.Title{Kind: g.Kind, Name: g.TitleText, Year: g.Year}
	if i := slices.IndexFunc(g.Languages, func(l string) bool { return l != "mul" }); i >= 0 {
		t.Language = g.Languages[i]
	}
	g.Title, g.Confidence, g.By = &t, Confident, "name"
	return nil
}

// Normalize is a title for comparing: lower case, letters and digits of any script,
// single spaces, "&" as "and", no leading "the".
func Normalize(s string) string {
	s = strings.ReplaceAll(strings.ToLower(s), "&", " and ")
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }), " ")
	return strings.TrimPrefix(s, "the ")
}

var (
	tmdbLink = regexp.MustCompile(`(?i)themoviedb\.org/(movie|tv)/(\d+)`)
	imdbID   = regexp.MustCompile(`(?i)\b(tt\d{6,10})\b`)
)

// ParseLink reads a TMDB link (themoviedb.org/tv/1399) or an IMDb link or id (tt0133093)
// out of text. kind is set for a TMDB link, which says whether it is a movie or a show.
func ParseLink(text string) (ids media.IDs, kind media.Kind, ok bool) {
	if m := tmdbLink.FindStringSubmatch(text); m != nil {
		ids.TMDB, _ = strconv.ParseInt(m[2], 10, 64)
		kind = media.KindMovie
		if strings.EqualFold(m[1], "tv") {
			kind = media.KindSeries
		}
		return ids, kind, true
	}
	if m := imdbID.FindStringSubmatch(text); m != nil {
		return media.IDs{IMDB: strings.ToLower(m[1])}, "", true
	}
	return ids, "", false
}
