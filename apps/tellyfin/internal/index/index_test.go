package index

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/chat"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/parse"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/store"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/telegram"
	"github.com/spf13/cobra"
)

// newTestIndexer needs a Python with guessit, like the parse tests:
// TELLYFIN_TEST_PYTHON=/path/to/python go test ./internal/index
func newTestIndexer(t *testing.T) (*Indexer, *store.Store) {
	t.Helper()
	python := os.Getenv("TELLYFIN_TEST_PYTHON")
	if python == "" {
		t.Skip("TELLYFIN_TEST_PYTHON is not set")
	}
	log := slog.New(slog.NewTextHandler(io.Discard, nil))
	db, err := store.Open(context.Background(), filepath.Join(t.TempDir(), "t.db"))
	if err != nil {
		t.Fatal(err)
	}
	p := parse.New(python, log)
	t.Cleanup(func() { p.Close(); _ = db.Close() })
	return New(db, p, log), db
}

// TestIndexAndSearchRealNames posts the real names of testdata into an indexed channel
// and searches them the way you would in chat.
func TestIndexAndSearchRealNames(t *testing.T) {
	ix, db := newTestIndexer(t)
	ctx := context.Background()
	must(t, db.SaveChannel(ctx, store.Channel{ID: 100, AccessHash: 1, Title: "Movies HQ"}))
	must(t, db.SetIndexed(ctx, 100, true))

	f, err := os.Open("../parse/testdata/names.jsonl")
	must(t, err)
	defer f.Close()
	s := bufio.NewScanner(f)
	for msg := 1; s.Scan(); msg++ {
		var row struct{ Name, Caption string }
		must(t, json.Unmarshal(s.Bytes(), &row))
		must(t, ix.OnPost(ctx, telegram.Post{ChatID: 100, MessageID: msg, Date: time.Unix(1_800_000_000, 0),
			FileName: row.Name, Caption: row.Caption, Size: 1 << 30, MimeType: "video/x-matroska", DocumentID: int64(msg)}))
	}
	// A sticker and a post in a channel that isn't indexed are both ignored.
	must(t, ix.OnPost(ctx, telegram.Post{ChatID: 100, MessageID: 9000, FileName: "sticker.webp", MimeType: "image/webp"}))
	must(t, ix.OnPost(ctx, telegram.Post{ChatID: 555, MessageID: 1, FileName: "Silo.S09E01.mkv", MimeType: "video/x-matroska"}))

	search := searchCommand{ix}
	for query, want := range map[string][]string{
		"kombusevi":           {"🎬 Kombuseevi (2025)", "9 files"}, // one letter missing
		"silo s2e4":           {"🎬 Silo", "S02E04", "1 file"},
		"the girlfriend 2025": {"🎬 The Girlfriend (2025)", "Movies HQ"},
		"harry potter":        {"S01E01", "S01E02"}, // names cut short, read from the caption
		"zzzz nothing":        {"Nothing indexed matches"},
	} {
		out, err := search.run(ctx, strings.Fields(query))
		must(t, err)
		if testing.Verbose() {
			t.Logf("/search %s\n%s", query, out)
		}
		for _, w := range want {
			if !strings.Contains(out, w) {
				t.Errorf("/search %s: missing %q in\n%s", query, w, out)
			}
		}
		if strings.Contains(out, "S09E01") || strings.Contains(out, "sticker") {
			t.Errorf("/search %s shows an ignored post:\n%s", query, out)
		}
	}
}

func TestLine(t *testing.T) {
	h := store.Hit{ReleaseID: 12, Season: 2, Episode: 3, EpisodeLast: 5, Resolution: "1080p", Source: "Web",
		Codec: "H.265", Languages: []string{"ta", "en"}, Size: 2 << 30,
		Places: []store.Place{{Channel: "Tamil HQ"}, {Channel: "Other"}}}
	if got, want := line(h), "  #12  S02E03–E05 · 1080p · Web · H.265 · ta+en · 2.0 GB · Tamil HQ (+1)"; got != want {
		t.Errorf("got  %q\nwant %q", got, want)
	}
}

func must(t *testing.T, err error) {
	t.Helper()
	if err != nil {
		t.Fatal(err)
	}
}

func TestCommandHelp(t *testing.T) {
	root := &cobra.Command{Use: "tellyfin"}
	ix := indexCommand{}.cobra()
	search := searchCommand{}.cobra()
	root.AddCommand(ix, search)
	for _, c := range []*cobra.Command{ix, search} {
		t.Log("\n" + chat.Help(c))
	}
	if got := chat.Help(ix); !strings.Contains(got, "• /index add <@channel | t.me link | id>: Index a channel") {
		t.Errorf("index help:\n%s", got)
	}
}
