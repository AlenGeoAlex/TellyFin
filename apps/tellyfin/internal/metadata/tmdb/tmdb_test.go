package tmdb

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/metadata"
)

// fakeTMDB answers like api.themoviedb.org/3 for a few titles.
func fakeTMDB(t *testing.T) *TMDB {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		q := r.URL.Query()
		if q.Get("api_key") != "key" {
			w.WriteHeader(http.StatusUnauthorized)
			w.Write([]byte(`{"status_code":7,"status_message":"Invalid API key"}`))
			return
		}
		switch r.URL.Path {
		case "/search/tv":
			if q.Get("first_air_date_year") == "2016" { // a wrong year finds nothing
				w.Write([]byte(`{"page":1,"results":[]}`))
				return
			}
			w.Write([]byte(`{"page":1,"results":[{"id":70523,"name":"Dark","original_name":"Dark","original_language":"de","first_air_date":"2017-12-01"}]}`))
		case "/tv/70523/alternative_titles":
			w.Write([]byte(`{"id":70523,"results":[{"iso_3166_1":"US","title":"Dark (US)","type":""}]}`))
		case "/movie/603":
			w.Write([]byte(`{"id":603,"title":"The Matrix","original_title":"The Matrix","original_language":"en","release_date":"1999-03-30","imdb_id":"tt0133093"}`))
		case "/find/tt0133093":
			if q.Get("external_source") != "imdb_id" {
				t.Errorf("find without external_source: %s", r.URL)
			}
			w.Write([]byte(`{"movie_results":[{"id":603,"title":"The Matrix","original_title":"The Matrix","original_language":"en","release_date":"1999-03-30"}],"tv_results":[]}`))
		default:
			w.WriteHeader(http.StatusNotFound)
			w.Write([]byte(`{"status_code":34,"status_message":"The resource you requested could not be found."}`))
		}
	}))
	t.Cleanup(srv.Close)
	c, err := New("key")
	if err != nil {
		t.Fatal(err)
	}
	old := c.c.GetBaseURL()
	c.c.SetCustomBaseURL(srv.URL) // a package variable in the library
	t.Cleanup(func() { c.c.SetCustomBaseURL(old) })
	return c
}

func TestSearch(t *testing.T) {
	c := fakeTMDB(t)
	if got, err := c.Search(context.Background(), metadata.Query{Text: "Dark", Year: 2016, Kind: media.KindSeries}); err != nil || len(got) != 0 {
		t.Fatalf("a wrong year: %+v %v", got, err)
	}
	got, err := c.Search(context.Background(), metadata.Query{Text: "Dark", Kind: media.KindSeries})
	if err != nil || len(got) != 1 {
		t.Fatalf("%+v %v", got, err)
	}
	want := media.Title{Kind: media.KindSeries, IDs: media.IDs{TMDB: 70523}, Name: "Dark", OriginalName: "Dark", Language: "de", Year: 2017}
	if got[0].Name != want.Name || got[0].IDs != want.IDs || got[0].Year != 2017 || got[0].Language != "de" {
		t.Fatalf("%+v", got[0])
	}
}

func TestLookup(t *testing.T) {
	c := fakeTMDB(t)
	m, err := c.Lookup(context.Background(), media.KindMovie, media.IDs{TMDB: 603})
	if err != nil || m.Name != "The Matrix" || m.IDs.IMDB != "tt0133093" || m.Year != 1999 {
		t.Fatalf("%+v %v", m, err)
	}
	m, err = c.Lookup(context.Background(), "", media.IDs{IMDB: "tt0133093"})
	if err != nil || m.IDs.TMDB != 603 || m.Kind != media.KindMovie {
		t.Fatalf("%+v %v", m, err)
	}
	if _, err := c.Lookup(context.Background(), media.KindSeries, media.IDs{TMDB: 1}); !errors.Is(err, metadata.ErrNotFound) {
		t.Fatalf("missing show: %v", err)
	}
	alt, err := c.AlternateTitles(context.Background(), media.Title{Kind: media.KindSeries, IDs: media.IDs{TMDB: 70523}})
	if err != nil || len(alt) != 1 || alt[0] != "Dark (US)" {
		t.Fatalf("%v %v", alt, err)
	}
}
