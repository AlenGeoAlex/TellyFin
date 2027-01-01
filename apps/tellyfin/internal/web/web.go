// Package web serves the index page: channels, titles and their files, search, the status
// of everything running, and download buttons; plus /healthz. It has no login of its own:
// it is reached only through the Cloudflare tunnel, behind Cloudflare Access. Downloads are
// POSTs, refused when they come from another site (CSRF).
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
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/dustin/go-humanize"
	xlanguage "golang.org/x/text/language"
	"golang.org/x/text/language/display"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/index"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/jobs"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/store"
)

//go:embed templates static
var files embed.FS

// Store is what the pages read from the database.
type Store interface {
	Channels(ctx context.Context) ([]store.Channel, error)
	GetChannel(ctx context.Context, id int64) (store.Channel, error)
	ChannelFiles(ctx context.Context, chatID int64, below, limit int) ([]store.Hit, error)
	OpenPrompts(ctx context.Context) ([]store.OpenPrompt, error)
	OpenQuestions(ctx context.Context) ([]store.Question, error)
}

// Catalog is the index read as titles, and /search.
type Catalog interface {
	Find(ctx context.Context, text string, limit int) ([]store.Hit, error)
	Titles(ctx context.Context, q store.TitleQuery) ([]store.TitleSummary, int, error)
	Title(ctx context.Context, key string, year int) (index.Title, error)
}

// Downloader queues an indexed file, as /get does.
type Downloader interface {
	Get(ctx context.Context, releaseID int64) error
}

// Jobs is what runs, waits and finished.
type Jobs interface {
	Running() []jobs.Status
	Queued(ctx context.Context, limit int) ([]jobs.Info, error)
	Finished(ctx context.Context, limit int) ([]jobs.Info, error)
}

// Deps are the parts of the bot the pages show and use.
type Deps struct {
	Store    Store
	Catalog  Catalog
	Download Downloader
	Jobs     Jobs
	// Healthy returns nil while the bot works (Telegram connected).
	Healthy func() error
}

const (
	pageSize   = 50
	maxResults = 100
	maxBatch   = 200 // files one download request may queue
)

type Server struct {
	Deps
	pages map[string]*template.Template
	log   *slog.Logger
}

func New(d Deps, log *slog.Logger) (*Server, error) {
	s := &Server{Deps: d, pages: map[string]*template.Template{}, log: log.With("component", "web")}
	for _, page := range []string{"channels", "channel", "search", "titles", "title", "status"} {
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
	mux.HandleFunc("GET /{$}", s.titles)
	mux.HandleFunc("GET /title", s.title)
	mux.HandleFunc("GET /channels", s.channels)
	mux.HandleFunc("GET /channels/{id}", s.channel)
	mux.HandleFunc("GET /search", s.search)
	mux.HandleFunc("GET /status", s.status)
	mux.HandleFunc("POST /download", s.download)
	mux.HandleFunc("GET /healthz", s.health)
	// A download button on another site (or a link in a message) must not queue downloads
	// through your browser's Access session.
	return http.NewCrossOriginProtection().Handler(mux)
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

func (s *Server) titles(w http.ResponseWriter, r *http.Request) {
	q := strings.TrimSpace(r.URL.Query().Get("q"))
	page := max(1, atoi(r.URL.Query().Get("page")))
	list, total, err := s.Catalog.Titles(r.Context(), store.TitleQuery{Text: q, Limit: pageSize, Offset: (page - 1) * pageSize})
	if err != nil {
		s.fail(w, err)
		return
	}
	data := map[string]any{"Nav": "titles", "Filter": q, "Titles": list, "Total": total, "Page": page, "Prev": page - 1, "Next": 0}
	if page*pageSize < total {
		data["Next"] = page + 1
	}
	s.render(w, "titles", "", data)
}

func (s *Server) title(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	t, err := s.Catalog.Title(r.Context(), q.Get("k"), atoi(q.Get("y")))
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	} else if err != nil {
		s.fail(w, err)
		return
	}
	prefs := index.Prefs{Resolution: q.Get("res"), Language: q.Get("lang")}
	var seasons []index.Season // what the download plan covers: one season, or all
	for _, sn := range t.Seasons {
		if q.Get("season") == "" || strconv.Itoa(sn.Number) == q.Get("season") {
			seasons = append(seasons, sn)
		}
	}
	plan := index.Pick(seasons, prefs)
	var size int64
	for _, c := range plan {
		size += c.File.Size
	}
	data := map[string]any{"Nav": "titles", "T": t, "Prefs": prefs, "Season": q.Get("season"), "Plan": plan, "PlanSize": size,
		"Resolutions": t.Resolutions, "Languages": t.Languages}
	if len(t.Resolutions) == 0 { // Title does not summarize; gather the choices from its files
		data["Resolutions"], data["Languages"] = choices(t)
	}
	part := ""
	if r.Header.Get("HX-Target") == "plan" { // the picker changed: only the plan
		part = "plan"
	}
	s.render(w, "title", part, data)
}

// download queues the posted files (id=…&id=…) and answers with a line for the button's place.
func (s *Server) download(w http.ResponseWriter, r *http.Request) {
	if err := r.ParseForm(); err != nil {
		http.Error(w, err.Error(), http.StatusBadRequest)
		return
	}
	ids := r.PostForm["id"]
	if len(ids) == 0 || len(ids) > maxBatch {
		http.Error(w, fmt.Sprintf("send 1 to %d files", maxBatch), http.StatusBadRequest)
		return
	}
	var failed []string
	for _, raw := range ids {
		id, err := strconv.ParseInt(raw, 10, 64)
		if err == nil {
			err = s.Download.Get(context.WithoutCancel(r.Context()), id)
		}
		if err != nil {
			s.log.Warn("download from the page failed", "release", raw, "err", err)
			failed = append(failed, fmt.Sprintf("#%s: %v", raw, err))
		}
	}
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	switch {
	case len(failed) == 0 && len(ids) == 1:
		fmt.Fprint(w, `<span class="ok">✓ queued</span>`)
	case len(failed) == 0:
		fmt.Fprintf(w, `<p class="ok">✓ %d files queued. Their status is in Saved Messages and on <a href="/status">Status</a>.</p>`, len(ids))
	default:
		fmt.Fprintf(w, `<p class="bad">%d of %d queued. %s</p>`, len(ids)-len(failed), len(ids),
			template.HTMLEscapeString(strings.Join(failed, "; ")))
	}
}

func (s *Server) channels(w http.ResponseWriter, r *http.Request) {
	list, err := s.Store.Channels(r.Context())
	if err != nil {
		s.fail(w, err)
		return
	}
	var n int
	for _, c := range list {
		n += c.Releases
	}
	s.render(w, "channels", "", map[string]any{"Nav": "channels", "Channels": list, "Files": n})
}

func (s *Server) channel(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseInt(r.PathValue("id"), 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	ch, err := s.Store.GetChannel(r.Context(), id)
	if errors.Is(err, store.ErrNotFound) {
		http.NotFound(w, r)
		return
	} else if err != nil {
		s.fail(w, err)
		return
	}
	below := atoi(r.URL.Query().Get("below"))
	hits, err := s.Store.ChannelFiles(r.Context(), id, below, pageSize)
	if err != nil {
		s.fail(w, err)
		return
	}
	data := map[string]any{"Nav": "channels", "Channel": ch, "Files": hits, "More": 0}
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
		if hits, err = s.Catalog.Find(r.Context(), q, maxResults); err != nil {
			s.fail(w, err)
			return
		}
	}
	s.render(w, "search", "", map[string]any{"Query": q, "Files": hits})
}

func (s *Server) status(w http.ResponseWriter, r *http.Request) {
	ctx := r.Context()
	queued, err := s.Jobs.Queued(ctx, 100)
	if err != nil {
		s.fail(w, err)
		return
	}
	finished, err := s.Jobs.Finished(ctx, 50)
	if err != nil {
		s.fail(w, err)
		return
	}
	prompts, err := s.Store.OpenPrompts(ctx)
	if err != nil {
		s.fail(w, err)
		return
	}
	questions, err := s.Store.OpenQuestions(ctx)
	if err != nil {
		s.fail(w, err)
		return
	}
	channels, err := s.Store.Channels(ctx)
	if err != nil {
		s.fail(w, err)
		return
	}
	names := map[int64]string{}
	var backfilling []store.Channel
	for _, c := range channels {
		names[c.ID] = c.Title
		if c.Indexed && !c.BackfillDone {
			backfilling = append(backfilling, c)
		}
	}
	healthErr := s.Healthy()
	data := map[string]any{"Nav": "status", "Connected": healthErr == nil, "Running": s.Jobs.Running(), "Queued": queued,
		"Finished": finished, "Prompts": prompts, "Questions": questions, "Backfilling": backfilling, "Names": names,
		"Now": time.Now()}
	part := ""
	if r.Header.Get("HX-Target") == "live" { // the 5-second refresh
		part = "live"
	}
	s.render(w, "status", part, data)
}

func (s *Server) health(w http.ResponseWriter, _ *http.Request) {
	if err := s.Healthy(); err != nil {
		http.Error(w, err.Error(), http.StatusServiceUnavailable)
		return
	}
	_, _ = w.Write([]byte("ok\n"))
}

// render writes a page, or with part set only that template of it.
func (s *Server) render(w http.ResponseWriter, page, part string, data map[string]any) {
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	if part == "" {
		part = "layout.html"
	}
	if err := s.pages[page].ExecuteTemplate(w, part, data); err != nil {
		s.log.Error("render", "page", page, "err", err)
	}
}

func (s *Server) fail(w http.ResponseWriter, err error) {
	s.log.Error("request failed", "err", err)
	http.Error(w, "something went wrong; see the logs", http.StatusInternalServerError)
}

// choices are the resolutions (best first) and languages a title's files have.
func choices(t index.Title) (res, langs []string) {
	add := func(h store.Hit) {
		if h.Resolution != "" && !slices.Contains(res, h.Resolution) {
			res = append(res, h.Resolution)
		}
		for _, l := range h.Languages {
			if !slices.Contains(langs, l) {
				langs = append(langs, l)
			}
		}
	}
	for _, h := range t.Movie {
		add(h)
	}
	for _, sn := range t.Seasons {
		for _, e := range sn.Episodes {
			for _, h := range e.Files {
				add(h)
			}
		}
	}
	slices.SortFunc(res, func(a, b string) int { return store.ResolutionRank(b) - store.ResolutionRank(a) })
	return res, langs
}

func atoi(s string) int {
	n, _ := strconv.Atoi(s)
	return n
}

var funcs = template.FuncMap{
	"size":    func(n int64) string { return humanize.IBytes(uint64(max(n, 0))) },
	"ago":     ago,
	"percent": func(f float64) string { return fmt.Sprintf("%.0f%%", f*100) },
	"episode": episode,
	"link":    link,
	"join":    strings.Join,
	"key":     media.Normalize,
	"lang":    language,
	"kind":    kindName,
	"prompt":  promptName,
	"since":   func(t, now time.Time) string { return humanize.RelTime(t, now, "ago", "from now") },
	"eps":     episodes,
	"dict": func(kv ...any) map[string]any { // pass several values to a template
		m := map[string]any{}
		for i := 0; i+1 < len(kv); i += 2 {
			m[kv[i].(string)] = kv[i+1]
		}
		return m
	},
	"plural": func(n int, word string) string {
		if n == 1 {
			return "1 " + word
		}
		return fmt.Sprintf("%d %ss", n, word)
	},
}

// ago is "3 minutes ago", or "never" for the zero time.
func ago(t time.Time) string {
	if t.IsZero() || t.Unix() <= 0 {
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

func kindName(k string) string {
	if n, ok := map[string]string{"download": "⬇️ download", "dlc": "🔓 DLC", "extract": "📂 extract", "file": "📚 library",
		"index_backfill": "🗂 backfill", "index_catchup": "🗂 catch-up"}[k]; ok {
		return n
	}
	return k
}

func promptName(k string) string {
	if n, ok := map[string]string{"password": "🔒 archive password", "identify": "❓ which title is this",
		"duplicate": "♊ already in the library", "mismatch": "📎 not the group's show", "group": "📎 which show is the group"}[k]; ok {
		return n
	}
	return k
}

// language is "Malayalam" for "ml".
func language(code string) string {
	if tag, err := xlanguage.Parse(code); err == nil {
		if name := display.English.Languages().Name(tag); name != "" {
			return name
		}
	}
	return code
}

// episodes is "E03", or runs like "E01, E03–E04" for a pack's numbers; "whole season" for none.
func episodes(n []int) string {
	if len(n) == 0 {
		return "whole season"
	}
	var parts []string
	for i := 0; i < len(n); {
		j := i
		for j+1 < len(n) && n[j+1] == n[j]+1 {
			j++
		}
		if j == i {
			parts = append(parts, fmt.Sprintf("E%02d", n[i]))
		} else {
			parts = append(parts, fmt.Sprintf("E%02d–E%02d", n[i], n[j]))
		}
		i = j + 1
	}
	return strings.Join(parts, ", ")
}
