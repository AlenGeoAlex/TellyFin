package download

import (
	"regexp"
	"slices"
	"strconv"
	"strings"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/identify"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
)

// Hints are what you can say about a drop-in in its caption, the message with its link, or
// after /get's file numbers:
//
//	pwd 671         the archive's password (also pw, pass, password; "pwd: 671")
//	e3, e3-5, s02e04, ep 7, episode 7
//	                only these episodes of a pack (a DLC or archive holding a season)
//	a TMDB or IMDb link
//	                what the file is, for the library step
type Hints struct {
	Password string    `json:"password,omitempty"`
	Episodes []EpRange `json:"episodes,omitempty"`
	// IDs and Kind come from a TMDB or IMDb link; Kind only from a TMDB link, which says it.
	IDs  media.IDs  `json:"ids,omitzero"`
	Kind media.Kind `json:"kind,omitempty"`
}

// EpRange is episodes First to Last, in Season if it is not 0.
type EpRange struct {
	Season int `json:"season,omitempty"`
	First  int `json:"first"`
	Last   int `json:"last"`
}

var (
	passwordHint = regexp.MustCompile(`(?i)(?:^|\s)(?:password|pass|pwd|pw)\s*[:=]?\s*(\S+)`)
	// "s02e04", "e3", "e3-5", "e03-e05"; the e must start a word or follow a season, so
	// codec tags such as "E-AC3" or "x265" are not episodes.
	episodeHint = regexp.MustCompile(`(?i)\b(?:s(\d{1,2}))?e(\d{1,4})(?:\s*-\s*e?(\d{1,4}))?\b`)
	epWordHint  = regexp.MustCompile(`(?i)\b(?:ep|episode)\.?\s*(\d{1,4})(?:\s*-\s*(\d{1,4}))?\b`)
)

// ParseHints reads hints out of free text. Text that is not a hint is ignored.
func ParseHints(text string) Hints {
	var h Hints
	h.IDs, h.Kind, _ = identify.ParseLink(text)
	// Links are taken out first, so a link's path is not read as an episode or password.
	text = linkPattern.ReplaceAllString(text, " ")
	if m := passwordHint.FindStringSubmatch(text); m != nil {
		h.Password = m[1]
		text = strings.Replace(text, m[0], " ", 1)
	}
	for _, m := range episodeHint.FindAllStringSubmatch(text, -1) {
		h.Episodes = append(h.Episodes, epRange(m[1], m[2], m[3]))
	}
	for _, m := range epWordHint.FindAllStringSubmatch(text, -1) {
		h.Episodes = append(h.Episodes, epRange("", m[1], m[2]))
	}
	return h
}

func epRange(season, first, last string) EpRange {
	r := EpRange{}
	r.Season, _ = strconv.Atoi(season)
	r.First, _ = strconv.Atoi(first)
	r.Last = r.First
	if n, err := strconv.Atoi(last); err == nil && n >= r.First {
		r.Last = n
	}
	return r
}

// Merge adds other's hints to h: a value h already has wins.
func (h Hints) Merge(other Hints) Hints {
	if h.Password == "" {
		h.Password = other.Password
	}
	if h.IDs == (media.IDs{}) {
		h.IDs, h.Kind = other.IDs, other.Kind
	}
	if len(h.Episodes) == 0 {
		h.Episodes = other.Episodes
	}
	return h
}

// Wants reports whether a file with this season and these episodes is one the hints ask
// for. Without episode hints every file is wanted; with them, a file without an episode
// number (an extra, a sample) is not.
func (h Hints) Wants(season int, episodes []int) bool {
	if len(h.Episodes) == 0 {
		return true
	}
	return slices.ContainsFunc(h.Episodes, func(r EpRange) bool {
		return (r.Season == 0 || season == 0 || r.Season == season) &&
			slices.ContainsFunc(episodes, func(e int) bool { return e >= r.First && e <= r.Last })
	})
}

// String is the hints for a status message, without the password.
func (h Hints) String() string {
	var parts []string
	for _, r := range h.Episodes {
		s := "e" + strconv.Itoa(r.First)
		if r.Season != 0 {
			s = "s" + strconv.Itoa(r.Season) + s
		}
		if r.Last != r.First {
			s += "-" + strconv.Itoa(r.Last)
		}
		parts = append(parts, s)
	}
	if h.Password != "" {
		parts = append(parts, "password given")
	}
	return strings.Join(parts, ", ")
}
