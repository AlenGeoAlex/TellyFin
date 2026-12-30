// Package parse reads release names: which title, year, season, episodes, quality and
// languages a file name (or its caption) describes.
//
// The work is done by guessit, taught TellyFin's patterns, in parser.py. It runs as one
// long-lived Python child process (starting Python takes ~0.3 s, a parse ~5 ms), spoken to
// in JSON lines over stdin/stdout. A dead or hung child is restarted on the next call.
package parse

import (
	_ "embed"
	"time"
)

//go:embed parser.py
var script string

// CallTimeout bounds one parse; a child that takes longer is killed and restarted.
const CallTimeout = 10 * time.Second

// Result is what a name describes. Zero values mean the name doesn't say.
type Result struct {
	// Used is "name" or "caption": the caption is parsed when the file name is cut short.
	Used         string `json:"used"`
	Kind         string `json:"kind"` // "movie" or "episode"
	Title        string `json:"title"`
	Year         int    `json:"year"`
	Season       int    `json:"season"`
	Episodes     []int  `json:"episodes"`
	EpisodeTitle string `json:"episode_title"`
	Resolution   string `json:"resolution"` // 1080p, 720p, ...
	Codec        string `json:"codec"`      // H.264, H.265, ...
	Source       string `json:"source"`     // Web, Blu-ray, ...
	// Languages are ISO 639-1 codes, or "mul" for multi-audio.
	Languages []string `json:"languages"`
	Group     string   `json:"group"`
}

type request struct {
	ID      uint64 `json:"id"`
	Name    string `json:"name"`
	Caption string `json:"caption,omitempty"`
}

type response struct {
	ID     uint64  `json:"id"`
	Result *Result `json:"result"`
	Error  string  `json:"error"`
	Ready  bool    `json:"ready"`
}
