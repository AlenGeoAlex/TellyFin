// Package media holds the domain types every other package speaks: what a title is,
// what a release (one file) is, and where a release can be fetched from.
// It has no dependencies on adapters, storage or Telegram.
package media

import (
	"path"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"
)

// Normalize is a title for comparing and grouping: lower case, letters and digits of any
// script, single spaces, "&" as "and", no leading "the".
func Normalize(s string) string {
	s = strings.ReplaceAll(strings.ToLower(s), "&", " and ")
	s = strings.Join(strings.FieldsFunc(s, func(r rune) bool { return !unicode.IsLetter(r) && !unicode.IsDigit(r) }), " ")
	return strings.TrimPrefix(s, "the ")
}

// FileExts are the file types worth indexing or downloading: video containers, archives
// (often split, password-protected releases) and DLC containers.
var FileExts = []string{".mkv", ".mp4", ".avi", ".m4v", ".ts", ".webm", ".rar", ".zip", ".7z", ".dlc"}

// IsMediaName reports whether a file name (or URL path) ends in one of FileExts, or is a
// part of a split archive (.7z.001, .r00).
func IsMediaName(name string) bool {
	return slices.Contains(FileExts, strings.ToLower(path.Ext(name))) || splitPart.MatchString(name)
}

var splitPart = regexp.MustCompile(`(?i)(\.7z\.\d{3}|\.r\d\d)$`)

// Kind is the type of a title. Routing (which sink, which numbering) is decided per kind.
type Kind string

const (
	KindMovie  Kind = "movie"
	KindSeries Kind = "series"
	KindAnime  Kind = "anime" // a series numbered by absolute episode
	KindOther  Kind = "other"
)

// IDs are the external identifiers of a title. Zero values mean unknown.
type IDs struct {
	TMDB int64
	IMDB string // with the tt prefix
	TVDB int64
}

// Title is a movie or show as a metadata provider describes it.
type Title struct {
	ID            int64 // TellyFin's own id, 0 until stored
	Kind          Kind
	IDs           IDs
	Name          string
	OriginalName  string
	Year          int
	Language      string // ISO 639-1 original language
	AlternateName []string
}

// EpisodeNumber locates one episode. A movie has no EpisodeNumber.
type EpisodeNumber struct {
	Season   int // 0 for specials
	Episode  int
	Absolute int // anime absolute number, 0 when unknown
}

// Quality is what the file is, independent of what it contains.
type Quality struct {
	Resolution string   // 2160p, 1080p, 720p, ...
	Codec      string   // x264, x265, AV1, ...
	Source     string   // WEB-DL, BluRay, HDTV, ...
	AudioLangs []string // ISO 639-1
}

// Release is one file. The same file reachable from several places is still one release.
type Release struct {
	ID        int64 // TellyFin's own id, 0 until stored
	FileName  string
	Caption   string
	Size      int64
	Duration  time.Duration
	Quality   Quality
	Locations []Location
}

// LocationType says which kind of fetcher can download a location.
type LocationType string

const (
	LocationTelegram LocationType = "telegram" // a message in a channel or chat
	LocationHost     LocationType = "host"     // a file-host mirror, e.g. from a DLC
	LocationURL      LocationType = "url"      // a plain HTTP(S) URL
)

type Availability string

const (
	AvailabilityOnline  Availability = "online"
	AvailabilityOffline Availability = "offline"
	AvailabilityUnknown Availability = "unknown"
)

// Location is one place a release can be downloaded from. Only the fields of its Type are set.
type Location struct {
	Type LocationType

	// LocationTelegram. ChatID is a channel id, or your own user id for Saved Messages.
	// AccessHash is the channel's, needed to ask Telegram for its messages.
	ChatID       int64
	AccessHash   int64
	MessageID    int
	FileUniqueID string

	// LocationHost and LocationURL
	Host string // e.g. pixeldrain.com
	URL  string

	Availability Availability
}

// Identified is a release matched to a title and the episodes it contains.
type Identified struct {
	Release    Release
	Title      Title
	Episodes   []EpisodeNumber // empty for a movie
	Confidence float64         // 0..1
	By         string          // name of the identification step that decided the title
}
