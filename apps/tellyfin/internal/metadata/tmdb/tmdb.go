// Package tmdb is the TMDB metadata provider, on github.com/cyruzin/golang-tmdb.
package tmdb

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"time"

	tmdb "github.com/cyruzin/golang-tmdb"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/metadata"
)

// TMDB looks titles up on themoviedb.org with an API key (v3).
//
// The library takes no context; each call is bounded by the client's 15 s timeout instead.
type TMDB struct{ c *tmdb.Client }

func New(apiKey string) (*TMDB, error) {
	c, err := tmdb.Init(apiKey)
	if err != nil {
		return nil, err
	}
	c.SetClientConfig(http.Client{Timeout: 15 * time.Second})
	c.SetClientAutoRetry() // waits out TMDB's 429s
	return &TMDB{c: c}, nil
}

func (*TMDB) Name() string { return "tmdb" }

func (*TMDB) Supports(kind media.Kind) bool {
	return kind == media.KindMovie || kind == media.KindSeries
}

// Search returns TMDB's matches, in TMDB's order, of the kind asked (movies when it is
// empty). TMDB matches the year exactly; the identify step also searches without it.
func (t *TMDB) Search(ctx context.Context, q metadata.Query) ([]media.Title, error) {
	opts := map[string]string{}
	if q.Kind == media.KindSeries {
		if q.Year != 0 {
			opts["first_air_date_year"] = strconv.Itoa(q.Year)
		}
		res, err := t.c.GetSearchTVShow(q.Text, opts)
		if err != nil {
			return nil, fmt.Errorf("tmdb: %w", err)
		}
		var out []media.Title
		for _, r := range res.Results {
			out = append(out, series(r.ID, r.Name, r.OriginalName, r.OriginalLanguage, r.FirstAirDate))
		}
		return out, nil
	}
	if q.Year != 0 {
		opts["year"] = strconv.Itoa(q.Year)
	}
	res, err := t.c.GetSearchMovies(q.Text, opts)
	if err != nil {
		return nil, fmt.Errorf("tmdb: %w", err)
	}
	var out []media.Title
	for _, r := range res.Results {
		out = append(out, movie(r.ID, r.Title, r.OriginalTitle, r.OriginalLanguage, r.ReleaseDate))
	}
	return out, nil
}

// Lookup finds a title by its TMDB id (kind says movie or series) or its IMDb id.
func (t *TMDB) Lookup(ctx context.Context, kind media.Kind, ids media.IDs) (*media.Title, error) {
	switch {
	case ids.TMDB != 0 && kind == media.KindSeries:
		d, err := t.c.GetTVDetails(int(ids.TMDB), nil)
		if err != nil {
			return nil, notFound(err)
		}
		s := series(d.ID, d.Name, d.OriginalName, d.OriginalLanguage, d.FirstAirDate)
		s.IDs.IMDB = ids.IMDB
		return &s, nil
	case ids.TMDB != 0:
		d, err := t.c.GetMovieDetails(int(ids.TMDB), nil)
		if err != nil {
			return nil, notFound(err)
		}
		m := movie(d.ID, d.Title, d.OriginalTitle, d.OriginalLanguage, d.ReleaseDate)
		m.IDs.IMDB = d.IMDbID
		return &m, nil
	case ids.IMDB != "":
		res, err := t.c.GetFindByID(ids.IMDB, map[string]string{"external_source": "imdb_id"})
		if err != nil {
			return nil, fmt.Errorf("tmdb: %w", err)
		}
		// An IMDb id names one title; it is a movie or a show whatever the file looked like,
		// unless TMDB knows the id as both, where kind decides.
		if len(res.MovieResults) > 0 && (kind != media.KindSeries || len(res.TvResults) == 0) {
			r := res.MovieResults[0]
			m := movie(r.ID, r.Title, r.OriginalTitle, r.OriginalLanguage, r.ReleaseDate)
			m.IDs.IMDB = ids.IMDB
			return &m, nil
		}
		if len(res.TvResults) > 0 {
			r := res.TvResults[0]
			s := series(r.ID, r.Name, r.OriginalName, r.OriginalLanguage, r.FirstAirDate)
			s.IDs.IMDB = ids.IMDB
			return &s, nil
		}
	}
	return nil, metadata.ErrNotFound
}

// AlternateTitles are a title's other names on TMDB (regional and translated titles),
// which a release is often named by.
func (t *TMDB) AlternateTitles(ctx context.Context, title media.Title) ([]string, error) {
	var out []string
	if title.Kind == media.KindSeries {
		res, err := t.c.GetTVAlternativeTitles(int(title.IDs.TMDB), nil)
		if err != nil {
			return nil, fmt.Errorf("tmdb: %w", err)
		}
		for _, a := range res.Results {
			out = append(out, a.Title)
		}
		return out, nil
	}
	res, err := t.c.GetMovieAlternativeTitles(int(title.IDs.TMDB), nil)
	if err != nil {
		return nil, fmt.Errorf("tmdb: %w", err)
	}
	for _, a := range res.Titles {
		out = append(out, a.Title)
	}
	return out, nil
}

// notFound turns TMDB's 404 into ErrNotFound; other errors stay, to be retried.
func notFound(err error) error {
	var e tmdb.Error
	if errors.As(err, &e) && e.StatusCode == 34 { // "The resource you requested could not be found."
		return metadata.ErrNotFound
	}
	return fmt.Errorf("tmdb: %w", err)
}

func movie(id int64, name, original, lang, date string) media.Title {
	return media.Title{Kind: media.KindMovie, IDs: media.IDs{TMDB: id}, Name: name, OriginalName: original,
		Language: lang, Year: year(date)}
}

func series(id int64, name, original, lang, date string) media.Title {
	return media.Title{Kind: media.KindSeries, IDs: media.IDs{TMDB: id}, Name: name, OriginalName: original,
		Language: lang, Year: year(date)}
}

// year reads "2017-12-01".
func year(date string) int {
	if len(date) < 4 {
		return 0
	}
	y, _ := strconv.Atoi(date[:4])
	return y
}
