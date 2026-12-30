package library

import (
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"syscall"

	"golang.org/x/text/language"
	"golang.org/x/text/language/display"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/identify"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
)

// Templates say where a file goes under the library root (MOVIE_PATH and SERIES_PATH, the
// TypeScript bot's names and placeholders):
//
//	{TITLE} {ORIGINAL_TITLE} {YEAR} {LANGUAGE_NAME} {LANGUAGE_CODE} {TMDB_ID} {IMDB_ID}
//	{SEASON} {SEASON_PAD} {EPISODE} {EPISODE_PAD} {SEASON_EPISODE} {RESOLUTION} {EXT}
//
// A placeholder with no value is left empty, and what it leaves behind ("()", "[tmdbid-]",
// doubled spaces) is tidied away.
type Templates struct {
	Movie, Series string
	// Languages names languages for {LANGUAGE_NAME} by ISO 639-1 code ("ml": "malayalam"),
	// the TypeScript bot's language.json; a code not in it gets its English name.
	Languages map[string]string
}

// LoadLanguages reads a language.json ({"ml": "malayalam", ...}); "" reads nothing.
func LoadLanguages(path string) (map[string]string, error) {
	if path == "" {
		return nil, nil
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	var m map[string]string
	if err := json.Unmarshal(b, &m); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return m, nil
}

var (
	placeholder  = regexp.MustCompile(`\{(\w+)\}`)
	placeholders = []string{"TITLE", "ORIGINAL_TITLE", "YEAR", "LANGUAGE_NAME", "LANGUAGE_CODE", "TMDB_ID", "IMDB_ID",
		"SEASON", "SEASON_PAD", "EPISODE", "EPISODE_PAD", "SEASON_EPISODE", "RESOLUTION", "EXT"}
)

// Check reports unknown placeholders, and a series template that would put every episode
// at the same path.
func (t Templates) Check() error {
	var errs []error
	for name, tmpl := range map[string]string{"MOVIE_PATH": t.Movie, "SERIES_PATH": t.Series} {
		for _, m := range placeholder.FindAllStringSubmatch(tmpl, -1) {
			if !slices.Contains(placeholders, m[1]) {
				errs = append(errs, fmt.Errorf("%s: unknown placeholder {%s}", name, m[1]))
			}
		}
		if !strings.Contains(tmpl, "{EXT}") {
			errs = append(errs, fmt.Errorf("%s needs {EXT}", name))
		}
	}
	if !strings.Contains(t.Series, "{SEASON_EPISODE}") && !strings.Contains(t.Series, "{EPISODE") {
		errs = append(errs, errors.New("SERIES_PATH needs {SEASON_EPISODE}, {EPISODE} or {EPISODE_PAD}"))
	}
	return errors.Join(errs...)
}

// render is the file's path under the root, from its template.
func (t Templates) render(id media.Identified, ext string) string {
	tmpl := t.Movie
	if id.Title.Kind == media.KindSeries {
		tmpl = t.Series
	}
	fields := fields(id, ext)
	if name, ok := t.Languages[id.Title.Language]; ok && name != "" {
		fields["LANGUAGE_NAME"] = clean(name)
	}
	out := placeholder.ReplaceAllStringFunc(tmpl, func(m string) string { return fields[m[1:len(m)-1]] })
	parts := strings.FieldsFunc(out, func(r rune) bool { return r == '/' || r == '\\' })
	for i, p := range parts {
		parts[i] = tidy(p)
	}
	return filepath.Join(slices.DeleteFunc(parts, func(p string) bool { return p == "" || p == "." || p == ".." })...)
}

func fields(id media.Identified, ext string) map[string]string {
	t := id.Title
	f := map[string]string{
		"TITLE":          clean(t.Name),
		"ORIGINAL_TITLE": clean(t.OriginalName),
		"LANGUAGE_NAME":  languageName(t.Language),
		"LANGUAGE_CODE":  t.Language,
		"IMDB_ID":        t.IDs.IMDB,
		"RESOLUTION":     id.Release.Quality.Resolution,
		"EXT":            strings.TrimPrefix(strings.ToLower(ext), "."),
	}
	if f["ORIGINAL_TITLE"] == "" {
		f["ORIGINAL_TITLE"] = f["TITLE"]
	}
	if t.Year != 0 {
		f["YEAR"] = strconv.Itoa(t.Year)
	}
	if t.IDs.TMDB != 0 {
		f["TMDB_ID"] = strconv.FormatInt(t.IDs.TMDB, 10)
	}
	if eps := id.Episodes; len(eps) > 0 {
		first, last := eps[0], eps[len(eps)-1]
		f["SEASON"] = strconv.Itoa(first.Season)
		f["SEASON_PAD"] = fmt.Sprintf("%02d", first.Season)
		f["EPISODE"] = strconv.Itoa(first.Episode)
		f["EPISODE_PAD"] = fmt.Sprintf("%02d", first.Episode)
		f["SEASON_EPISODE"] = fmt.Sprintf("S%02dE%02d", first.Season, first.Episode)
		if last.Episode != first.Episode { // a double episode: S01E01-E02, as Jellyfin reads it
			f["EPISODE"] += "-" + strconv.Itoa(last.Episode)
			f["EPISODE_PAD"] += fmt.Sprintf("-%02d", last.Episode)
			f["SEASON_EPISODE"] += fmt.Sprintf("-E%02d", last.Episode)
		}
	}
	return f
}

// languageName is "Malayalam" for "ml"; "Unknown" without a language, as the TypeScript bot named it.
func languageName(code string) string {
	if code == "" {
		return "Unknown"
	}
	if tag, err := language.Parse(code); err == nil {
		if name := display.English.Languages().Name(tag); name != "" {
			return name
		}
	}
	return code
}

var (
	emptyBrackets = regexp.MustCompile(`\(\s*\)|\[\s*\]|\[\w+-\]`) // "()" from a missing year, "[tmdbid-]" from a missing id
	spaceBefore   = regexp.MustCompile(`\s+([.,)\]])`)
	danglingDash  = regexp.MustCompile(`\s+-\s*(\.|$)`) // "Title - .mkv" from a missing {RESOLUTION}
	spaces        = regexp.MustCompile(`\s{2,}`)
)

// tidy removes what empty placeholders leave in one path component.
func tidy(p string) string {
	p = emptyBrackets.ReplaceAllString(p, "")
	p = danglingDash.ReplaceAllString(p, "$1")
	p = spaceBefore.ReplaceAllString(p, "$1")
	p = spaces.ReplaceAllString(p, " ")
	return strings.Trim(p, " -.")
}

// clean makes a title safe as a file name: no path separators or characters Windows and
// Samba refuse.
func clean(s string) string {
	return strings.TrimSpace(strings.Map(func(r rune) rune {
		if strings.ContainsRune(`<>:"/\|?*`, r) || r < 32 {
			return -1
		}
		return r
	}, s))
}

// resolve joins rel to root, reusing folders that are already there under a slightly
// different name, so a show's episodes stay in one folder however the title was spelled
// this time: a different case ("malayalam" for "Malayalam"), a tag ("Dark (2017)
// [tmdbid-70523]") or a year one of them lacks ("Dark" and "Dark (2017)").
func resolve(root, rel string) string {
	dir, file := filepath.Split(rel)
	cur := root
	for _, part := range strings.Split(filepath.Clean(dir), string(filepath.Separator)) {
		if part == "." || part == "" {
			continue
		}
		cur = filepath.Join(cur, existingFolder(cur, part))
	}
	return filepath.Join(cur, file)
}

var (
	tags     = regexp.MustCompile(`\[[^\]]*\]|\{[^}]*\}`)
	yearPart = regexp.MustCompile(`\(\d{4}\)`)
)

func folderKey(name string) string { return identify.Normalize(tags.ReplaceAllString(name, "")) }

// existingFolder returns the name of the folder in dir that is the same as want: want
// itself if it exists or nothing matches. It compares names as listed, not with Stat,
// which ignores case on macOS and Windows disks.
func existingFolder(dir, want string) string {
	entries, err := os.ReadDir(dir)
	if err != nil {
		return want
	}
	if slices.ContainsFunc(entries, func(e os.DirEntry) bool { return e.Name() == want }) {
		return want
	}
	key, bare := folderKey(want), folderKey(yearPart.ReplaceAllString(want, ""))
	hasYear := yearPart.MatchString(want)
	var loose []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if folderKey(e.Name()) == key {
			return e.Name()
		}
		// The same title, one with a year and one without. Two different years are two
		// titles (a remake), never the same folder.
		if hasYear != yearPart.MatchString(e.Name()) && folderKey(yearPart.ReplaceAllString(e.Name(), "")) == bare {
			loose = append(loose, e.Name())
		}
	}
	if len(loose) == 1 {
		return loose[0]
	}
	return want
}

// VideoExts are the files filed into the library; anything else stays in DOWNLOAD_DIR.
var VideoExts = []string{".mkv", ".mp4", ".avi", ".m4v", ".ts", ".webm"}

// SubtitleExts are moved along with the video they are named after.
var SubtitleExts = []string{".srt", ".ass", ".ssa", ".sub", ".idx", ".vtt"}

func IsVideo(name string) bool {
	return slices.Contains(VideoExts, strings.ToLower(filepath.Ext(name)))
}

var episodeTag = regexp.MustCompile(`(?i)\bS(\d{1,2})E(\d{1,4})(?:-?E(\d{1,4}))?\b`)

// duplicates lists the videos already in the library that are what id is: for an episode,
// a video in its folder with one of its episode numbers; for a movie, any video in its
// folder when the template gives each movie its own folder, else a video with its name.
func duplicates(dst string, id media.Identified, ownFolder bool) []string {
	dir := filepath.Dir(dst)
	entries, err := os.ReadDir(dir)
	if err != nil {
		return nil
	}
	base := identify.Normalize(strings.TrimSuffix(filepath.Base(dst), filepath.Ext(dst)))
	var out []string
	for _, e := range entries {
		if e.IsDir() || !IsVideo(e.Name()) {
			continue
		}
		name := e.Name()
		same := false
		switch {
		case id.Title.Kind == media.KindSeries:
			same = sharesEpisode(name, id.Episodes)
		case ownFolder:
			same = true
		default:
			same = strings.HasPrefix(identify.Normalize(strings.TrimSuffix(name, filepath.Ext(name))), base)
		}
		if same {
			out = append(out, filepath.Join(dir, name))
		}
	}
	return out
}

func sharesEpisode(name string, eps []media.EpisodeNumber) bool {
	m := episodeTag.FindStringSubmatch(name)
	if m == nil {
		return false
	}
	season, _ := strconv.Atoi(m[1])
	first, _ := strconv.Atoi(m[2])
	last := first
	if m[3] != "" {
		last, _ = strconv.Atoi(m[3])
	}
	return slices.ContainsFunc(eps, func(e media.EpisodeNumber) bool {
		return e.Season == season && e.Episode >= first && e.Episode <= last
	})
}

// versioned is dst with a " - 1080p" label (" - 2" without a resolution), and " (2)",
// " (3)", ... after it if that is taken too: a second copy next to the first.
func versioned(dst, resolution string) string {
	ext := filepath.Ext(dst)
	base := strings.TrimSuffix(dst, ext)
	label := resolution
	if label == "" {
		label = "2"
	}
	for i := 1; ; i++ {
		p := fmt.Sprintf("%s - %s%s", base, label, ext)
		if i > 1 {
			p = fmt.Sprintf("%s - %s (%d)%s", base, label, i, ext)
		}
		if _, err := os.Lstat(p); errors.Is(err, os.ErrNotExist) {
			return p
		}
	}
}

// sidecars are the subtitles next to video that belong to it: "Show.S01E01.en.srt" for
// "Show.S01E01.mkv". It returns each with what follows the video's name (".en.srt").
func sidecars(video string) map[string]string {
	dir := filepath.Dir(video)
	stem := strings.TrimSuffix(filepath.Base(video), filepath.Ext(video))
	entries, _ := os.ReadDir(dir)
	out := map[string]string{}
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() && slices.Contains(SubtitleExts, strings.ToLower(filepath.Ext(name))) &&
			strings.HasPrefix(name, stem+".") {
			out[filepath.Join(dir, name)] = strings.TrimPrefix(name, stem)
		}
	}
	return out
}

// move renames src to dst, copying when they are on different disks (DOWNLOAD_DIR should be
// on the library's disk, so it is a rename). The copy goes to a temporary name first, so
// Jellyfin never sees half a file.
func move(src, dst string) error {
	if err := os.MkdirAll(filepath.Dir(dst), 0o755); err != nil {
		return err
	}
	err := os.Rename(src, dst)
	if !errors.Is(err, syscall.EXDEV) {
		return err
	}
	tmp := dst + ".tellyfin-copy"
	if err := copyFile(src, tmp); err != nil {
		_ = os.Remove(tmp)
		return err
	}
	if err := os.Rename(tmp, dst); err != nil {
		return err
	}
	return os.Remove(src)
}

func copyFile(src, dst string) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}
