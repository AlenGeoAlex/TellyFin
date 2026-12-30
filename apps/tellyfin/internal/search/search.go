// Package search defines where /search looks for releases. The local index is the only
// provider for now; live Telegram search or a Stremio addon can be added beside it later.
package search

import (
	"context"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
)

type Query struct {
	Text    string
	Kind    media.Kind // empty means any
	IDs     media.IDs  // set when the query is a TMDB/IMDb link
	Episode *media.EpisodeNumber
	// Season without Episode asks for a whole season.
	Season *int
	Limit  int
	Offset int
}

type Result struct {
	Release media.Release
	// Identified is set when the release has been matched to a title.
	Identified *media.Identified
	Score      float64
	Provider   string
}

type Provider interface {
	Name() string
	Search(ctx context.Context, q Query) ([]Result, error)
}
