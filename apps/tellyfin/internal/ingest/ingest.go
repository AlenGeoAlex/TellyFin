// Package ingest defines how releases enter TellyFin.
//
// There are two shapes:
//   - a Source runs continuously and discovers releases on its own (e.g. an indexed Telegram channel);
//   - an Expander turns one thing you hand the userbot into releases (e.g. a DLC file, a list of URLs).
//
// Both produce Discovered values; ingest stores them and queues identification.
package ingest

import (
	"context"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/identify"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
)

// Discovered is a release found by a source, before identification.
type Discovered struct {
	Release media.Release
	// Hints carries context the source knows, e.g. the channel title or an explicit TMDB link in a caption.
	Hints identify.Hints
	// Group ties releases that arrived together (a DLC, an album, a season pack) so they are identified as one batch.
	Group string
}

// EmitFunc hands a discovered release to ingest. It returns an error only when the release could not be stored.
type EmitFunc func(ctx context.Context, d Discovered) error

type Source interface {
	Name() string

	// Run discovers releases until ctx is cancelled. It must resume where it stopped after a restart
	// (keeping its own cursor in the store) and return only on cancellation or a fatal error.
	Run(ctx context.Context, emit EmitFunc) error
}

// Input is something you sent to the userbot.
type Input struct {
	ChatID    int64
	MessageID int
	Text      string
	// FileName and OpenFile are set when the message has a document.
	FileName string
	OpenFile func(ctx context.Context) (path string, err error)
}

type Expander interface {
	Name() string

	// CanExpand reports whether this expander understands in, e.g. by file extension or URL pattern.
	CanExpand(in Input) bool

	// Expand turns in into releases. It may take minutes (e.g. waiting for JDownloader's link grabber)
	// and should respect ctx.
	Expand(ctx context.Context, in Input) ([]Discovered, error)
}
