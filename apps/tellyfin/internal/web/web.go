// Package web serves a read-only page of the index: the channels, their files and a search,
// plus /healthz. It has no login of its own: it is reached only through the Cloudflare
// tunnel, behind Cloudflare Access.
package web

import (
	"context"
	"embed"
	"errors"
	"fmt"
	"html/template"
	"io/fs"
	"log/slog"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/dustin/go-humanize"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/store"
)

//go:embed templates static
var files embed.FS

// Index is what the page reads.
type Index interface {
	Channels(ctx context.Context) ([]store.Channel, error)
	GetChannel(ctx context.Context, id int64) (store.Channel, error)
	ChannelFiles(ctx context.Context, chatID int64, below, limit int) ([]store.Hit, error)
}

// Finder is /search: free text read like a file name ("silo s2e4").
type Finder interface {
	Find(ctx context.Context, text string, limit int) ([]store.Hit, error)
}

const (
	pageSize   = 50
	maxResults = 100
)

type Server struct {
	index   Index
	find    Finder
	healthy func() error
	pages   map[string]*template.Template
	log     *slog.Logger
}

// New builds the server; healthy returns nil while the bot works (Telegram connected).
func New(index Index, find Finder, healthy func() error, log *slog.Logger) (*Server, error) {
	s := &Server{index: index, find: find, healthy: healthy, pages: map[string]*template.Template{},
		log: log.With("component", "web")}
	funcs := template.FuncMap{
		"size":    func(n int64) string { return humanize.IBytes(uint64(max(n, 0))) },
		"ago":     ago,
		"percent": func(f float64) string { return fmt.Sprintf("%.0f%%", f*100) },
		"episode": episode,
		"link":    link,
		"join":    strings.Join,
	}
	for _, page := range []string{"channels", "channel", "search"} {
		t, err := template.New("layout.html").Funcs(funcs).ParseFS(files, "templates/layout.html", "templates/"+page+".html")
		if err != nil {
			return nil, err
		}
		s.pages[page] = t
	}
	return s, nil
}

// Handler routes the page's requests.
func (s *Server) Handler() http.Handler {
	static, _ := fs.Sub(files, "static")
	mux := http.NewServeMux()
	mux.Handle("GET /static/", http.StripPrefix("/static/", http.FileServerFS(static)))
	mux.HandleFunc("GET /{$}", s.channels)
	mux.HandleFunc("GET /channels/{id}", s.channel)
	mux.HandleFunc("GET /search", s.search)
	mux.HandleFunc("GET /healthz", s.health)
	return mux
}

// Run serves on addr until ctx ends.
func (s *Server) Run(ctx context.Context, addr string) error {
	srv := &http.Server{Addr: addr, Handler: s.Handler(), ReadHeaderTimeout: 10 * time.Second}
	go func() {
		<-ctx.Done()
		shut, cancel := context.WithTimeout(context.WithoutCancel(ctx), 5*time.Second)
		defer cancel()
		_ = srv.Shutdown(shut)
	}()
	s.log.Info("serving the index page", "addr", addr)
	if err := srv.ListenAndServe(); !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}

func (s *Server) channels(w http.ResponseWriter, r *http.Request) {
	list, err := s.index.Channels(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	var files int
	for _, c := range list {
		files += c.Releases
	}
	s.render(w, "channels", "", map[string]any{"Channels": list, "Files": files})
}

func (s *Server) channel(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	ch, err := s.index.GetChannel(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	} else if err != nil {
		s.fail(w, err)
		return
	}
	below, _ := strconv.Atoi(r.URL.Query().Get("below"))
	hits, err := s.index.ChannelFiles(r.Context(), id, below, pageSize)
	if err != nil {
		s.fail(w, err)
		return
	}
	data := map[string]any{"Channel": ch, "Files": hits, "More": 0}
	if len(hits) == pageSize {
		data["More"] = hits[len(hits)-1].Places[0].MessageID
	}
	part := ""
	if below > 0 { // "load more": only the next rows
		part = "rows"
	}
	s.render(w, "channel", part, data)
}

func (s *Server) search(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	var hits []store.Hit
	if q != "" {
		var err error
		if hits, err = s.find.Find(r.Context(), q, maxResults); err != nil {
			s.fail(w, err)
			return
		}
	}
	s.render(w, "search", "", map[string]any{"Query": q, "Files": hits})
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	if err := s.healthy(); err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	_, _ = w.Write([]byte("ok\n"))
}

// render writes a page, or with part set only that template of it.
func (s *Server) render(w http.ResponseWriter, page, part string, data map[string]any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	t := s.pages[page]
	if part == "" {
		part = "layout.html"
	}
	if err := t.ExecuteTemplate(w, part, data); err != nil {
		s.log.Error("render", "page", page, "err", err)
	}
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	s.log.Error("request failed", "err", err)
	http.Error(w, "something went wrong; see the logs", http.StatusInternalServerError)
}

// ago is "3 minutes ago", or "never" for the zero time.
func ago(t time.Time) string {
	if t.IsZero() {
		return "never"
	}
	return humanize.Time(t)
}

// episode is "S02E04", "S02E04–E06", "S02" or "" for a hit.
func episode(h store.Hit) string {
	switch {
	case h.Episode == 0 && h.Season == 0:
		return ""
	case h.Episode == 0:
		return fmt.Sprintf("S%02d", h.Season)
	case h.EpisodeLast > h.Episode:
		return fmt.Sprintf("S%02dE%02d–E%02d", h.Season, h.Episode, h.EpisodeLast)
	}
	return fmt.Sprintf("S%02dE%02d", h.Season, h.Episode)
}

// link opens a post in Telegram; t.me/c links work for members of private channels too.
func link(p store.Place) string {
	return fmt.Sprintf("https://t.me/c/%d/%d", p.ChatID, p.MessageID)
}
