// Package metadata defines where title information comes from. TMDB is the first provider;
// others (TVDB, AniList) can be added for kinds TMDB covers poorly.
package metadata

import (
	"context"
	"errors"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
)

var ErrNotFound = errors.New("title not found")

type Query struct {
	Text     string
	Year     int        // 0 when unknown; providers should allow ±1
	Kind     media.Kind // empty searches every kind the provider supports
	Language string     // ISO 639-1 hint for regional titles
}

type Provider interface {
	Name() string

	// Supports reports whether this provider has data for kind.
	Supports(kind media.Kind) bool

	// Search returns candidates, best first.
	Search(ctx context.Context, q Query) ([]media.Title, error)

	// Lookup resolves a title from any known id (e.g. an IMDb id you pasted) and fills in the other ids.
	Lookup(ctx context.Context, kind media.Kind, ids media.IDs) (*media.Title, error)
}

type Episode struct {
	Number media.EpisodeNumber
	Name   string
}

// AlternateTitles is optionally implemented by providers that know a title's other names
// (regional and translated titles), used to score search results.
type AlternateTitles interface {
	AlternateTitles(ctx context.Context, t media.Title) ([]string, error)
}

// EpisodeProvider is optionally implemented by providers that know episode lists,
// used to map anime absolute numbers and to validate season/episode guesses.
type EpisodeProvider interface {
	Episodes(ctx context.Context, title media.Title, season int) ([]Episode, error)
}
