package library

import (
	"bytes"
	"context"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/spf13/cobra"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/chat"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/identify"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/metadata"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/parse"
)

type parser map[string]parse.Result

func (p parser) Parse(_ context.Context, name, _ string) (parse.Result, error) { return p[name], nil }

// shows is TMDB with a few shows.
type shows map[string][]media.Title

func (shows) Name() string             { return "fake" }
func (shows) Supports(media.Kind) bool { return true }
func (s shows) Search(_ context.Context, q metadata.Query) ([]media.Title, error) {
	return s[q.Text], nil
}
func (s shows) Lookup(_ context.Context, _ media.Kind, ids media.IDs) (*media.Title, error) {
	for _, ts := range s {
		for _, t := range ts {
			if t.IDs == ids {
				return &t, nil
			}
		}
	}
	return nil, metadata.ErrNotFound
}

var silo = media.Title{Kind: media.KindSeries, Name: "Silo", Year: 2023, IDs: media.IDs{TMDB: 125988}}

// groupEnv is a library with the real identification chain over fakes: a group's show
// first, then TMDB.
func groupEnv(t *testing.T) env {
	t.Helper()
	e := setup(t, nil)
	tmdb := shows{"Dark": {dark}, "Silo": {silo}, "Kadhal": {
		{Kind: media.KindSeries, Name: "Kadhal", Year: 2004, IDs: media.IDs{TMDB: 1}},
		{Kind: media.KindSeries, Name: "Kadhal", Year: 1990, IDs: media.IDs{TMDB: 2}}}}
	names := parser{
		"Dark.S01E03.mkv": {Kind: "episode", Title: "Dark", Season: 1, Episodes: []int{3}},
		"Ep 04.mkv":       {Kind: "episode", Episodes: []int{4}},
		"Silo.S01E01.mkv": {Kind: "episode", Title: "Silo", Season: 1, Episodes: []int{1}},
	}
	e.l.ident = identify.NewChain(identify.Parser{P: names}, identify.Explicit{Provider: tmdb},
		identify.Group{Aliases: e.db}, identify.Alias{Aliases: e.db}, identify.Search{Provider: tmdb}).Learning(e.db)
	e.l.UseTitles(tmdb)
	return e
}

// run runs a chat command as a message with this id, replying to replyTo.
func (e env) run(t *testing.T, build func() *cobra.Command, id, replyTo int, args ...string) string {
	t.Helper()
	cmd := build()
	var out bytes.Buffer
	cmd.SetOut(&out)
	cmd.SetErr(&out)
	cmd.SetArgs(args)
	if err := cmd.ExecuteContext(chat.WithMessage(context.Background(), chat.Message{ID: id, ReplyTo: replyTo})); err != nil {
		t.Fatalf("%v: %v", args, err)
	}
	return out.String()
}

// drop is a video you sent while the group may be open: tagged, downloaded, and its file
// job queued with status message status.
func (e env) drop(t *testing.T, name string, status int) Request {
	t.Helper()
	ref, receipt, ok, err := e.l.Tag(context.Background(), status-100, name)
	if err != nil || !ok || !strings.Contains(receipt, "group file") {
		t.Fatalf("not tagged: %q %v", receipt, err)
	}
	if err := e.l.Queued(context.Background(), ref, int64(status), status); err != nil {
		t.Fatal(err)
	}
	return Request{Path: e.download(t, name, name), Name: name, Status: status, Group: ref}
}

func TestGroupFilesEpisodesAndUndo(t *testing.T) {
	e := groupEnv(t)
	e.run(t, e.l.groupCommand, 1, 0, "Dark")
	if !strings.HasPrefix(e.msgs.sent[0], "📎 Group open: Dark (2017)") {
		t.Fatalf("%q", e.msgs.sent)
	}

	// a name with only an episode number is the group's show
	e.file(t, e.drop(t, "Ep 04.mkv", 200))
	season := filepath.Join(e.root, "shows/German/Dark (2017)/Season 01")
	if _, err := os.Stat(filepath.Join(season, "Dark S01E04.mkv")); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(e.msgs.of(200), "group file 1") {
		t.Fatalf("receipt %q", e.msgs.of(200))
	}

	// another show's name is asked about; "alone" identifies it on its own
	e.file(t, e.drop(t, "Silo.S01E01.mkv", 201))
	if !strings.Contains(e.msgs.of(201), `looks like "Silo", not Dark (2017)`) {
		t.Fatalf("not asked: %q", e.msgs.of(201))
	}
	e.answer(t, 201, "alone")
	w := e.waiting(t)
	if len(w) != 1 {
		t.Fatalf("queued %+v", w)
	}
	e.file(t, w[0])
	if _, err := os.Stat(filepath.Join(e.root, "shows/Unknown/Silo (2023)/Season 01/Silo S01E01.mkv")); err != nil {
		t.Fatal(err)
	}

	// /undo as a reply to the first file's status takes it out of the library
	out := e.run(t, e.l.undoCommand, 2, 200)
	if !strings.Contains(out, "deleted from the library") {
		t.Fatalf("%q", out)
	}
	if _, err := os.Stat(filepath.Join(season, "Dark S01E04.mkv")); !os.IsNotExist(err) {
		t.Fatal("undone file still in the library")
	}
	show := e.run(t, e.l.groupCommand, 3, 0, "show")
	if !strings.Contains(show, "1. Ep 04.mkv · taken out") || !strings.Contains(show, "2. Silo.S01E01.mkv · identified on its own") {
		t.Fatalf("%q", show)
	}

	// a file taken out while downloading is deleted when its file job runs
	r := e.drop(t, "Dark.S01E03.mkv", 202)
	e.run(t, e.l.undoCommand, 4, 0) // alone: the last file
	e.file(t, r)
	if _, err := os.Stat(r.Path); !os.IsNotExist(err) {
		t.Fatal("a file taken out of the group was kept")
	}

	e.run(t, e.l.groupCommand, 5, 0, "done")
	if _, _, ok, _ := e.l.Tag(context.Background(), 300, "Dark.S01E05.mkv"); ok {
		t.Fatal("tagged after /group done")
	}
}

func TestGroupAsksWhichShow(t *testing.T) {
	e := groupEnv(t)
	e.run(t, e.l.groupCommand, 1, 0, "Kadhal")
	if len(e.msgs.sent) != 1 || !strings.Contains(e.msgs.sent[0], "Which show is \"Kadhal\"?\n1. Kadhal (2004)") {
		t.Fatalf("%q", e.msgs.sent)
	}
	e.answer(t, 101, "2")
	if !strings.HasPrefix(e.msgs.sent[1], "📎 Group open: Kadhal (1990)") {
		t.Fatalf("%q", e.msgs.sent)
	}
	// with the year it is clear
	e.run(t, e.l.groupCommand, 2, 0, "Kadhal", "2004")
	if !strings.HasPrefix(e.msgs.sent[2], "📎 Group open: Kadhal (2004)") {
		t.Fatalf("%q", e.msgs.sent)
	}
}

func TestAnsweredLinkIsLearned(t *testing.T) {
	e := groupEnv(t)
	src := e.download(t, "Silo.S01E01.mkv", "x")
	// TMDB is asked "Silo" and answers Silo: filed, and the name learned
	e.file(t, Request{Path: src, Name: "Silo.S01E01.mkv", Status: 9})
	out := e.run(t, e.l.aliasCommand, 1, 0)
	if !strings.Contains(out, "silo → Silo (2023) (from TMDB)") {
		t.Fatalf("%q", out)
	}
	e.run(t, e.l.aliasCommand, 2, 0, "remove", "Silo")
	if out := e.run(t, e.l.aliasCommand, 3, 0); !strings.Contains(out, "No names") {
		t.Fatalf("%q", out)
	}
}

// relay hands what the router sends to a channel, for TestGroupThroughTheRouter.
type relay chan string

func (r relay) Send(_ context.Context, _ chat.Chat, text string, _ int) (int, error) {
	r <- text
	return 1, nil
}
func (relay) Edit(context.Context, chat.Chat, int, string) error { return nil }

// /group's argument is a show's name, but "done" and "show" are subcommands.
func TestGroupThroughTheRouter(t *testing.T) {
	e := groupEnv(t)
	sent := make(relay, 4)
	e.l.send = sent
	r := chat.NewRouter(sent, slog.New(slog.NewTextHandler(io.Discard, nil)))
	r.Add(e.l.Commands()...)
	for _, c := range [][2]string{
		{"/group Dark", "📎 Group open: Dark (2017)"},
		{"/group show", "📎 Dark (2017) (open), 0 files"},
		{"/group done", "📎 Group closed."},
	} {
		text, want := c[0], c[1]
		r.Handle(context.Background(), chat.Message{ID: 5}, text)
		select {
		case got := <-sent:
			if !strings.HasPrefix(got, want) {
				t.Errorf("%s: %q", text, got)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("%s: no reply", text)
		}
	}
}
