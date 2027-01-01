package store

import (
	"context"
	"database/sql"
	"fmt"
	"slices"
	"strings"
	"time"
)

// Query is a search of the index. Text matches the title, file name and caption,
// tolerating small typos; the other fields filter when set.
type Query struct {
	Text    string
	Year    int
	Season  int
	Episode int
	Limit   int // releases; 0 means 50
}

// Hit is one indexed file and every place it can be fetched from.
type Hit struct {
	ReleaseID   int64
	Kind        string
	Title       string
	Year        int
	Season      int
	Episode     int
	EpisodeLast int
	Resolution  string
	Codec       string
	Source      string
	Languages   []string
	Size        int64
	FileName    string
	PostedAt    time.Time
	Fetched     bool // a download of it finished
	Places      []Place
	Score       float64 // share of the query's trigrams found, 0..1
}

// Place is a message a file was posted in.
type Place struct {
	ChatID    int64
	MessageID int
	Channel   string // channel title, empty if the chat is not a known channel
}

// minScore is how much of the query must match: one wrong letter in a 10-letter title still
// leaves ~70% of its trigrams, while unrelated titles share few.
const minScore = 0.6

// Search finds indexed files. FTS5's trigram index finds candidates sharing any trigram of
// the query; they are then scored by how many of the query's trigrams they contain.
func (s *Store) Search(ctx context.Context, q Query) ([]Hit, error) {
	grams := trigrams(q.Text)
	if len(grams) == 0 {
		return nil, nil
	}
	quoted := make([]string, len(grams))
	for i, g := range grams {
		quoted[i] = `"` + strings.ReplaceAll(g, `"`, `""`) + `"`
	}
	where, args := []string{"release_fts MATCH ?"}, []any{strings.Join(quoted, " OR ")}
	for col, v := range map[string]int{"r.parsed_year": q.Year, "r.parsed_season": q.Season} {
		if v != 0 {
			where, args = append(where, col+" = ?"), append(args, v)
		}
	}
	if q.Episode != 0 { // a file with episodes 3–5 answers a search for episode 4
		where = append(where, "r.parsed_episode <= ? AND IFNULL(r.parsed_episode_last, r.parsed_episode) >= ?")
		args = append(args, q.Episode, q.Episode)
	}

	rows, err := s.db.QueryContext(ctx, `SELECT `+hitColumns+`, IFNULL(r.caption, '')
		FROM release_fts JOIN release r ON r.id = release_fts.rowid
		WHERE `+strings.Join(where, " AND ")+`
		ORDER BY release_fts.rank LIMIT 500`, args...)
	if err != nil {
		return nil, fmt.Errorf("search: %w", err)
	}
	defer rows.Close()

	var hits []Hit
	for rows.Next() {
		var h Hit
		var caption string
		if err := scanHit(rows, &h, &caption); err != nil {
			return nil, err
		}
		if h.Score = coverage(grams, h.Title+" "+h.FileName+" "+caption); h.Score < minScore {
			continue
		}
		hits = append(hits, h)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}

	slices.SortStableFunc(hits, func(a, b Hit) int {
		if a.Score != b.Score {
			return cmpFloat(b.Score, a.Score)
		}
		return strings.Compare(a.Title, b.Title)
	})
	if limit := cmpOr(q.Limit, 50); len(hits) > limit {
		hits = hits[:limit]
	}
	return hits, s.addPlaces(ctx, hits)
}

// ChannelFiles lists the files indexed from one chat, newest post first, below message id
// below (0: from the newest). Each hit's one place is that post; page on with the last
// hit's Places[0].MessageID.
func (s *Store) ChannelFiles(ctx context.Context, chatID int64, below, limit int) ([]Hit, error) {
	if below <= 0 {
		below = 1<<31 - 1
	}
	rows, err := s.db.QueryContext(ctx, `SELECT `+hitColumns+`, rs.message_id, IFNULL(rs.posted_at, 0)
		FROM release_source rs JOIN release r ON r.id = rs.release_id
		WHERE rs.chat_id = ? AND rs.message_id < ?
		ORDER BY rs.message_id DESC LIMIT ?`, chatID, below, cmpOr(limit, 50))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var hits []Hit
	for rows.Next() {
		var h Hit
		var p Place
		var posted int64
		if err := scanHit(rows, &h, &p.MessageID, &posted); err != nil {
			return nil, err
		}
		p.ChatID, h.PostedAt, h.Places = chatID, time.Unix(posted, 0), []Place{p}
		hits = append(hits, h)
	}
	return hits, rows.Err()
}

// hitColumns are the release columns scanHit reads, for queries aliasing release as r.
const hitColumns = `r.id, IFNULL(r.parsed_kind, ''), r.parsed_title, IFNULL(r.parsed_year, 0), IFNULL(r.parsed_season, 0),
	IFNULL(r.parsed_episode, 0), IFNULL(r.parsed_episode_last, 0), IFNULL(r.resolution, ''), IFNULL(r.codec, ''),
	IFNULL(r.source_tag, ''), IFNULL(r.audio_langs, ''), IFNULL(r.size, 0), r.file_name, r.fetched_at IS NOT NULL`

// scanHit reads hitColumns into h, then any further columns into more.
func scanHit(rows *sql.Rows, h *Hit, more ...any) error {
	var langs string
	dest := append([]any{&h.ReleaseID, &h.Kind, &h.Title, &h.Year, &h.Season, &h.Episode, &h.EpisodeLast,
		&h.Resolution, &h.Codec, &h.Source, &langs, &h.Size, &h.FileName, &h.Fetched}, more...)
	if err := rows.Scan(dest...); err != nil {
		return err
	}
	if langs != "" {
		h.Languages = strings.Split(langs, ",")
	}
	return nil
}

// addPlaces fills each hit's messages, newest first.
func (s *Store) addPlaces(ctx context.Context, hits []Hit) error {
	for i := range hits {
		rows, err := s.db.QueryContext(ctx, `
			SELECT rs.chat_id, rs.message_id, IFNULL(c.title, ''), IFNULL(rs.posted_at, 0)
			FROM release_source rs LEFT JOIN channel c ON c.id = rs.chat_id
			WHERE rs.release_id = ? AND rs.type = 'telegram' AND rs.status = 'active'
			ORDER BY rs.posted_at DESC`, hits[i].ReleaseID)
		if err != nil {
			return err
		}
		for rows.Next() {
			var p Place
			var posted int64
			if err := rows.Scan(&p.ChatID, &p.MessageID, &p.Channel, &posted); err != nil {
				rows.Close()
				return err
			}
			if hits[i].PostedAt.IsZero() {
				hits[i].PostedAt = time.Unix(posted, 0)
			}
			hits[i].Places = append(hits[i].Places, p)
		}
		rows.Close()
		if err := rows.Err(); err != nil {
			return err
		}
	}
	return nil
}

// trigrams returns the distinct three-letter pieces of each word of text, lower-cased,
// as FTS5's trigram tokenizer indexes them (case-insensitively). Words under three
// letters have none.
func trigrams(text string) []string {
	var out []string
	seen := map[string]bool{}
	for _, w := range strings.FieldsFunc(strings.ToLower(text), func(r rune) bool {
		return !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r > 127)
	}) {
		rs := []rune(w)
		for i := 0; i+3 <= len(rs); i++ {
			if g := string(rs[i : i+3]); !seen[g] {
				seen[g] = true
				out = append(out, g)
			}
		}
	}
	return out
}

// coverage is the share of grams found in text.
func coverage(grams []string, text string) float64 {
	text = strings.ToLower(text)
	found := 0
	for _, g := range grams {
		if strings.Contains(text, g) {
			found++
		}
	}
	return float64(found) / float64(len(grams))
}

func cmpFloat(a, b float64) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}
	return 0
}

func cmpOr(v, fallback int) int {
	if v == 0 {
		return fallback
	}
	return v
}
