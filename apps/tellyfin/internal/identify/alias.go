package identify

import (
	"context"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
)

// Aliases are the names titles are known by: learned from your answers and from clear
// TMDB matches (the store's alias table).
type Aliases interface {
	FindAlias(ctx context.Context, name string, kind media.Kind) ([]media.Title, error)
	Learn(ctx context.Context, name string, t media.Title, source string) error
	AliasesOf(ctx context.Context, t media.Title) ([]string, error)
}

// Alias matches the parsed name against the names learned before. A name that two titles
// share is used only when the year tells them apart.
type Alias struct{ Aliases Aliases }

func (Alias) Name() string { return "alias" }

func (a Alias) Apply(ctx context.Context, _ media.Release, _ Hints, g *Guess) error {
	if g.Title != nil || g.TitleText == "" {
		return nil
	}
	found, err := a.Aliases.FindAlias(ctx, Normalize(g.TitleText), g.Kind)
	if err != nil {
		return err
	}
	var fits []media.Title
	for _, t := range found {
		if yearFits(g.Year, t.Year) {
			fits = append(fits, t)
		}
	}
	if len(fits) == 1 {
		g.Title, g.Confidence, g.By = &fits[0], 0.95, "alias"
	}
	return nil
}

func yearFits(want, got int) bool {
	return want == 0 || got == 0 || want-got <= 1 && got-want <= 1
}

// Group takes the group's show for a file sent in a group, unless the file's name clearly
// names another title: then it returns a *MismatchError, so you are asked.
type Group struct{ Aliases Aliases } // Aliases may be nil

func (Group) Name() string { return "group" }

func (gr Group) Apply(ctx context.Context, _ media.Release, h Hints, g *Guess) error {
	if h.Group == nil {
		return nil
	}
	if !h.GroupConfirmed && g.TitleText != "" {
		var known []string
		if gr.Aliases != nil {
			known, _ = gr.Aliases.AliasesOf(ctx, *h.Group)
		}
		if !SameTitle(g.TitleText, *h.Group, known...) {
			return &MismatchError{Looks: g.TitleText, Group: *h.Group}
		}
	}
	t := *h.Group
	g.Title, g.Confidence, g.By, g.Kind = &t, 1, "group", t.Kind
	return nil
}
