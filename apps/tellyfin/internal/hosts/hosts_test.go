package hosts

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/fetch"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
)

const content = "0123456789abcdefghij"

// serveFile answers with content, honoring Range like a real host.
func serveFile(w http.ResponseWriter, r *http.Request, name string) {
	w.Header().Set("Content-Disposition", fmt.Sprintf(`attachment; filename="%s"`, name))
	w.Header().Set("Content-Type", "application/octet-stream")
	http.ServeContent(w, r, name, time.Time{}, bytes.NewReader([]byte(content)))
}

func noProgress(fetch.Progress) {}

func TestPixeldrainSignsInAndResumes(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if _, key, _ := r.BasicAuth(); key != "secret" {
			http.Error(w, `{"value":"unauthorized"}`, http.StatusUnauthorized)
			return
		}
		switch r.URL.Path {
		case "/api/file/abc123":
			serveFile(w, r, "Dune.mkv")
		case "/api/file/abc123/info":
			fmt.Fprint(w, `{"name":"Dune.mkv","size":20}`)
		default:
			http.Error(w, `{"value":"not_found"}`, http.StatusNotFound)
		}
	}))
	defer srv.Close()
	p := NewPixeldrain("secret")
	p.api = srv.URL + "/api"
	loc := media.Location{Type: media.LocationHost, Host: "pixeldrain.com", URL: "https://pixeldrain.com/u/abc123"}
	if !p.CanFetch(loc) || p.CanFetch(media.Location{Type: media.LocationHost, Host: "pixeldrain.com", URL: "https://pixeldrain.com/l/list"}) {
		t.Fatal("CanFetch")
	}

	dest := filepath.Join(t.TempDir(), "x.part")
	if err := os.WriteFile(dest, []byte(content[:7]), 0o600); err != nil { // an earlier attempt's bytes
		t.Fatal(err)
	}
	res, err := p.Fetch(context.Background(), loc, dest, noProgress)
	if got, _ := os.ReadFile(dest); err != nil || string(got) != content || res.Name != "Dune.mkv" {
		t.Fatalf("fetch %q %+v %v", got, res, err)
	}
	if info, err := p.Describe(context.Background(), loc); err != nil || info.Name != "Dune.mkv" || info.Size != 20 {
		t.Fatalf("describe %+v %v", info, err)
	}
	gone := loc
	gone.URL = "https://pixeldrain.com/u/missing"
	if _, err := p.Describe(context.Background(), gone); !errors.Is(err, fetch.ErrGone) {
		t.Fatalf("missing file: %v", err)
	}
	p.key = "wrong"
	if _, err := p.Fetch(context.Background(), loc, filepath.Join(t.TempDir(), "y"), noProgress); !errors.Is(err, fetch.ErrUnsupported) {
		t.Fatalf("bad key: %v", err)
	}
}

// fileKeeperSite is a fake filekeeper.net: a cookie set on a redirect, a countdown page, a
// form that redirects to the file, and the API.
func fileKeeperSite(t *testing.T, page string) *httptest.Server {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /abc123", func(w http.ResponseWriter, r *http.Request) {
		http.SetCookie(w, &http.Cookie{Name: "xfss", Value: "s1"})
		http.Redirect(w, r, "/abc123/download", http.StatusFound)
	})
	mux.HandleFunc("GET /abc123/download", func(w http.ResponseWriter, r *http.Request) {
		if c, err := r.Cookie("xfss"); err != nil || c.Value != "s1" {
			http.Error(w, "no session", http.StatusForbidden)
			return
		}
		fmt.Fprint(w, page)
	})
	mux.HandleFunc("POST /abc123/download", func(w http.ResponseWriter, r *http.Request) {
		if r.FormValue("op") != "download2" || r.FormValue("id") != "abc123" || r.FormValue("rand") != "r9" {
			http.Error(w, "bad form", http.StatusBadRequest)
			return
		}
		http.Redirect(w, r, "/files/Dune.mkv", http.StatusFound)
	})
	mux.HandleFunc("GET /files/Dune.mkv", func(w http.ResponseWriter, r *http.Request) { serveFile(w, r, "Dune.mkv") })
	mux.HandleFunc("GET /api/file/direct_link", func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Query().Get("key") != "k" {
			fmt.Fprint(w, `{"status":403,"msg":"bad key"}`)
			return
		}
		fmt.Fprintf(w, `{"status":200,"result":{"url":"http://%s/files/Dune.mkv"}}`, r.Host)
	})
	return httptest.NewServer(mux)
}

const freePage = `<html><div class="x" id="download-countdown" data-code="abc123" data-rand="r9" data-countdown="3"
	data-has-captcha="false" data-has-password="false" data-method="Free Download"></div></html>`

func TestFileKeeper(t *testing.T) {
	loc := media.Location{Type: media.LocationHost, Host: "filekeeper.net", URL: "https://filekeeper.net/abc123/Dune.mkv"}
	for name, c := range map[string]struct {
		key, page string
		want      error
	}{
		"free page":     {page: freePage},
		"api key":       {key: "k", page: "unused"},
		"bad key, free": {key: "nope", page: freePage},
		"captcha":       {page: strings.Replace(freePage, `data-has-captcha="false"`, `data-has-captcha="true"`, 1), want: fetch.ErrUnsupported},
		"removed file":  {page: "<html>File Not Found</html>", want: fetch.ErrGone},
	} {
		t.Run(name, func(t *testing.T) {
			srv := fileKeeperSite(t, c.page)
			defer srv.Close()
			f := NewFileKeeper(c.key)
			f.base = srv.URL
			var waited time.Duration
			f.wait = func(_ context.Context, d time.Duration) error { waited = d; return nil }
			if !f.CanFetch(loc) {
				t.Fatal("CanFetch")
			}
			dest := filepath.Join(t.TempDir(), "x.part")
			_, err := f.Fetch(context.Background(), loc, dest, noProgress)
			if c.want != nil {
				if !errors.Is(err, c.want) {
					t.Fatalf("got %v, want %v", err, c.want)
				}
				return
			}
			if got, _ := os.ReadFile(dest); err != nil || string(got) != content {
				t.Fatalf("fetch %q %v", got, err)
			}
			if c.key != "k" && waited != 4*time.Second {
				t.Fatalf("countdown wait %s", waited)
			}
		})
	}
}

func TestDirectRefusesWebPages(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path == "/Dune.mkv" {
			serveFile(w, r, "Dune.mkv")
			return
		}
		fmt.Fprint(w, "<html>an article</html>")
	}))
	defer srv.Close()
	d := NewDirect()
	file := media.Location{Type: media.LocationURL, URL: srv.URL + "/Dune.mkv"}
	if info, err := d.Describe(context.Background(), file); err != nil || info.Name != "Dune.mkv" || info.Size != 20 {
		t.Fatalf("describe %+v %v", info, err)
	}
	page := media.Location{Type: media.LocationURL, URL: srv.URL + "/watch.mkv"}
	if _, err := d.Fetch(context.Background(), page, filepath.Join(t.TempDir(), "x"), noProgress); !errors.Is(err, fetch.ErrGone) {
		t.Fatalf("web page: %v", err)
	}
}

// A server that says it takes ranges but sends the whole file must not have it appended to
// the partial file: the attempt fails, the partial file goes, and the next attempt is clean.
func TestResumeNotHonored(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Accept-Ranges", "bytes")
		w.Header().Set("Content-Type", "application/octet-stream")
		w.Header().Set("Content-Length", fmt.Sprint(len(content)))
		if r.Method == http.MethodGet {
			fmt.Fprint(w, content) // ignores Range: always 200 with everything
		}
	}))
	defer srv.Close()
	d := NewDirect()
	loc := media.Location{Type: media.LocationURL, URL: srv.URL + "/Dune.mkv"}
	dest := filepath.Join(t.TempDir(), "x.part")
	if err := os.WriteFile(dest, []byte(content[:7]), 0o600); err != nil {
		t.Fatal(err)
	}
	if _, err := d.Fetch(context.Background(), loc, dest, noProgress); !errors.Is(err, errNotResumed) {
		t.Fatalf("first attempt: %v", err)
	}
	if _, err := os.Stat(dest); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("partial file kept: %v", err)
	}
	if _, err := d.Fetch(context.Background(), loc, dest, noProgress); err != nil {
		t.Fatal(err)
	}
	if got, _ := os.ReadFile(dest); string(got) != content {
		t.Fatalf("file %q", got)
	}
}
