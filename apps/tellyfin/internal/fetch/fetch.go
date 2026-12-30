// Package fetch defines how a release's bytes are downloaded from one of its locations.
//
// Each way of downloading is a Fetcher: Telegram messages (internal/telegram), file hosts
// and direct links (internal/hosts, one file per host). The download job orders a release's
// locations by host priority and tries each with the first fetcher that can handle it.
package fetch

import (
	"context"
	"errors"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
)

var (
	// ErrGone means the location no longer has the file (a deleted message, a removed
	// upload): the download moves on to the next location and never retries this one.
	ErrGone = errors.New("file is gone from this location")
	// ErrUnsupported means the file is there but cannot be downloaded unattended (a captcha,
	// a password page): the download moves on to the next location.
	ErrUnsupported = errors.New("cannot be downloaded unattended")
)

// Skip reports whether err means "try the next location" rather than "retry later".
func Skip(err error) bool { return errors.Is(err, ErrGone) || errors.Is(err, ErrUnsupported) }

type Fetcher interface {
	// Name is used in logs and status messages.
	Name() string

	// CanFetch reports whether this fetcher can download from loc.
	CanFetch(loc media.Location) bool

	// Fetch downloads loc into destPath. If destPath already holds a partial file from an
	// earlier attempt at the same location, a fetcher that can resume continues from its
	// size; otherwise it starts over. Fetch must report progress regularly (the job runner
	// treats silence as a stall) and stop promptly when ctx is cancelled.
	Fetch(ctx context.Context, loc media.Location, destPath string, progress ProgressFunc) (Result, error)
}

// Result is what a fetch learned about the file.
type Result struct {
	Name string // the file's own name, "" if the location doesn't say
}

// Describer is implemented by fetchers that can look at a location without downloading it,
// so a dropped link's status can show the file's name and size, or say at once that it is dead.
type Describer interface {
	Describe(ctx context.Context, loc media.Location) (Info, error)
}

type Info struct {
	Name string
	Size int64 // 0 when unknown
}

type Progress struct {
	Downloaded int64
	Total      int64 // 0 when unknown
}

type ProgressFunc func(Progress)

// Fallback marks a fetcher that takes any link (JDownloader): it is tried after the others,
// and a link it alone would take is not treated as a download link.
type Fallback interface {
	Fallback()
}
