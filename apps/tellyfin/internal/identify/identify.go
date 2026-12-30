// Package identify works out which title and episodes a release is.
//
// Identification is a chain of Steps that share one Guess. Each step can fill in or
// correct part of it: an explicit-link step sets the title outright, the parser sets
// title text, season and episode, and the metadata step turns title text into a real
// Title. The chain stops as soon as the guess is confident; if it never gets there,
// identification asks you.
package identify

import (
	"context"
	"fmt"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
)

// Hints is context from outside the file name.
type Hints struct {
	Caption      string
	ChannelTitle string
	// IDs from a link or id you gave (caption, reply, /series session); trusted over everything else.
	IDs media.IDs
	// Kind and Episodes, when you stated them explicitly (e.g. "S02E05" in a reply).
	Kind     media.Kind
	Episodes []media.EpisodeNumber
	// Group is the show of the group the file was sent in (/group): only its episode is left
	// to work out. GroupConfirmed says you confirmed the file belongs, whatever its name says.
	Group          *media.Title
	GroupConfirmed bool
}

// Guess is the shared, progressively refined answer.
type Guess struct {
	// Text understanding of the name.
	TitleText string
	Year      int
	Kind      media.Kind
	Episodes  []media.EpisodeNumber
	Quality   media.Quality
	Languages []string // ISO 639-1 codes the name gives, or "mul"

	// Title is set once a step has matched a real title.
	Title      *media.Title
	Confidence float64 // 0..1, confidence in Title
	By         string  // step that set Title

	// Candidates are kept by steps that found several plausible titles, to offer when asking you.
	Candidates []media.Title
}

type Step interface {
	Name() string

	// Apply refines g using release and hints. A step that has nothing to add returns nil without changing g.
	// Errors are for failures (network, model), not for "could not tell".
	Apply(ctx context.Context, release media.Release, hints Hints, g *Guess) error
}

// NeedsInputError is returned when the chain finished without a confident title.
// The job is parked and you are shown Candidates (if any) to pick from, or asked for a link.
type NeedsInputError struct {
	Guess  Guess
	Reason string // what is missing, in words for you
}

func (e *NeedsInputError) Error() string {
	return fmt.Sprintf("could not identify %q: %s", e.Guess.TitleText, e.Reason)
}

// MismatchError is returned for a file sent in a group whose name clearly names another
// title: it is not added to the group without asking.
type MismatchError struct {
	Looks string      // the title the name gives
	Group media.Title // the group's show
}

func (e *MismatchError) Error() string {
	return fmt.Sprintf("the name says %q, not the group's %q", e.Looks, e.Group.Name)
}
