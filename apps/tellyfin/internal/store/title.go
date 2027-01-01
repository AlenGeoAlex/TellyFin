package store

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
)

// TitleSummary is one title of the index: the files whose names parse to the same title
// (normalized) and year, however they spell it.
type TitleSummary struct {
	Key         string // media.Normalize of the title
	Title       string // as one of its files spells it
	Year        int    // 0 when no file names one
	Series      bool   // some file has a season or an episode
	Files       int
	Channels    int
	Newest      time.Time // newest post of any of its files
	Resolutions []string  // best first
	Languages   []string
}

// TitleQuery filters Titles; Text matches the normalized title.
type TitleQuery struct {
	Text          string
	Limit, Offset int // Limit 0 means 50
}

// Titles lists the index's titles, newest post first, and how many there are in all.
// A file naming no year joins its title's only year, so "Thudarum" and "Thudarum 2025"
// are one title; with two years ("Drishyam 2013", "Drishyam 2021") it stays apart.
func (s *Store) Titles(ctx context.Context, q TitleQuery) ([]TitleSummary, int, error) {
	where, args := "r.title_key IS NOT NULL AND r.title_key != ''", []any{}
	if key := media.Normalize(q.Text); key != "" {
		where += " AND r.title_key LIKE ? ESCAPE '\\'"
		args = append(args, "%"+likeEscape(key)+"%")
	}
	rows, err := s.db.QueryContext(ctx, `
		SELECT r.title_key, IFNULL(r.parsed_year, 0), MAX(r.parsed_title), COUNT(DISTINCT r.id),
			MAX(r.parsed_season IS NOT NULL OR r.parsed_episode IS NOT NULL),
			IFNULL(GROUP_CONCAT(DISTINCT r.resolution), ''), IFNULL(GROUP_CONCAT(DISTINCT r.audio_langs), ''),
			COUNT(DISTINCT rs.chat_id), IFNULL(MAX(rs.posted_at), 0)
		FROM release r LEFT JOIN release_source rs ON rs.release_id = r.id AND rs.status = 'active'
		WHERE `+where+`
		GROUP BY r.title_key, IFNULL(r.parsed_year, 0)`, args...)
	if err != nil {
		return nil, 0, err
	}
	defer rows.Close()
	var all []TitleSummary
	for rows.Next() {
		var t TitleSummary
		var res, langs string
		var posted int64
		if err := rows.Scan(&t.Key, &t.Year, &t.Title, &t.Files, &t.Series, &res, &langs, &t.Channels, &posted); err != nil {
			return nil, 0, err
		}
		t.Newest, t.Resolutions, t.Languages = time.Unix(posted, 0), split(res), split(langs)
		all = append(all, t)
	}
	if err := rows.Err(); err != nil {
		return nil, 0, err
	}

	all = mergeNoYear(all)
	for i := range all {
		slices.SortFunc(all[i].Resolutions, func(a, b string) int { return ResolutionRank(b) - ResolutionRank(a) })
	}
	slices.SortStableFunc(all, func(a, b TitleSummary) int {
		if c := b.Newest.Compare(a.Newest); c != 0 {
			return c
		}
		return strings.Compare(a.Key, b.Key)
	})
	total := len(all)
	start := min(q.Offset, total)
	return all[start:min(start+cmpOr(q.Limit, 50), total)], total, nil
}

// TitleFiles lists every file of one title (as Titles groups them), each with its posts.
func (s *Store) TitleFiles(ctx context.Context, key string, year int) ([]Hit, error) {
	rows, err := s.db.QueryContext(ctx, `SELECT `+hitColumns+` FROM release r WHERE r.title_key = ?
		ORDER BY r.parsed_season, r.parsed_episode, r.id`, key)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var hits []Hit
	years := map[int]bool{}
	for rows.Next() {
		var h Hit
		if err := scanHit(rows, &h); err != nil {
			return nil, err
		}
		hits = append(hits, h)
		if h.Year != 0 {
			years[h.Year] = true
		}
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	// The same rule as Titles: no year joins the only year there is, so asking for year 0
	// of a title with one year is asking for that year.
	if year == 0 && len(years) == 1 {
		for y := range years {
			year = y
		}
	}
	hits = slices.DeleteFunc(hits, func(h Hit) bool {
		return h.Year != year && !(h.Year == 0 && len(years) == 1 && years[year])
	})
	return hits, s.addPlaces(ctx, hits)
}

// MarkFetched records that a download of the file finished.
func (s *Store) MarkFetched(ctx context.Context, releaseID int64) error {
	_, err := s.db.ExecContext(ctx, `UPDATE release SET fetched_at = ? WHERE id = ?`, s.now().Unix(), releaseID)
	return err
}

// ResolutionRank orders resolutions by their lines, "1080p" as 1080; 4K is 2160, unknown 0.
func ResolutionRank(r string) int {
	if strings.EqualFold(r, "4k") {
		return 2160
	}
	n, _ := strconv.Atoi(strings.TrimSuffix(strings.TrimSuffix(strings.ToLower(r), "p"), "i"))
	return n
}

// mergeNoYear folds a title's no-year row into its dated row when it has exactly one.
func mergeNoYear(all []TitleSummary) []TitleSummary {
	only := map[string]int{} // key → index of its one dated row; -1 when it has several
	for i, t := range all {
		if t.Year == 0 {
			continue
		}
		if _, seen := only[t.Key]; seen {
			only[t.Key] = -1
		} else {
			only[t.Key] = i
		}
	}
	out := make([]TitleSummary, 0, len(all))
	folded := map[int]bool{}
	for i, t := range all {
		if j, ok := only[t.Key]; t.Year == 0 && ok && j >= 0 {
			into := &all[j]
			into.Files += t.Files
			into.Series = into.Series || t.Series
			into.Channels = max(into.Channels, t.Channels) // a lower bound: the channels may overlap
			if t.Newest.After(into.Newest) {
				into.Newest = t.Newest
			}
			into.Resolutions = union(into.Resolutions, t.Resolutions)
			into.Languages = union(into.Languages, t.Languages)
			folded[i] = true
		}
	}
	for i, t := range all {
		if !folded[i] {
			out = append(out, t)
		}
	}
	return out
}

// fillTitleKeys sets title_key on files indexed before it existed.
func (s *Store) fillTitleKeys(ctx context.Context) error {
	rows, err := s.db.QueryContext(ctx, `SELECT id, parsed_title FROM release WHERE title_key IS NULL AND parsed_title != ''`)
	if err != nil {
		return err
	}
	type row struct {
		id    int64
		title string
	}
	var todo []row
	for rows.Next() {
		var r row
		if err := rows.Scan(&r.id, &r.title); err != nil {
			rows.Close()
			return err
		}
		todo = append(todo, r)
	}
	rows.Close()
	if err := rows.Err(); err != nil || len(todo) == 0 {
		return err
	}
	tx, err := s.db.BeginTx(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }()
	for _, r := range todo {
		if _, err := tx.ExecContext(ctx, `UPDATE release SET title_key = ? WHERE id = ?`, media.Normalize(r.title), r.id); err != nil {
			return err
		}
	}
	return tx.Commit()
}

// split reads GROUP_CONCAT of comma lists into distinct values.
func split(s string) []string {
	var out []string
	for _, v := range strings.Split(s, ",") {
		if v = strings.TrimSpace(v); v != "" && !slices.Contains(out, v) {
			out = append(out, v)
		}
	}
	return out
}

func union(a, b []string) []string {
	for _, v := range b {
		if !slices.Contains(a, v) {
			a = append(a, v)
		}
	}
	return a
}

func likeEscape(s string) string {
	return strings.NewReplacer(`\`, `\\`, `%`, `\%`, `_`, `\_`).Replace(s)
}
