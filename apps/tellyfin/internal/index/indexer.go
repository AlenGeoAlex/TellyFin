// Package index keeps the searchable index of files posted in the channels you opt in to.
//
// Files enter three ways, all ending in Save:
//   - live: new posts arrive as Telegram updates while TellyFin runs;
//   - backfill: a job reads an opted-in channel's history once, newest to oldest, page by page;
//   - catch-up: at startup (or when Telegram reports lost updates) a job reads what was
//     posted since the newest indexed message.
//
// Saving the same message twice is harmless, so the three can overlap.
package index

import (
	"context"
	"errors"
	"log/slog"
	"sync/atomic"
	"time"

	"github.com/gotd/td/tg"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/jobs"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/parse"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/store"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/telegram"
)

type Indexer struct {
	store  *store.Store
	parser *parse.Parser
	log    *slog.Logger
	api    atomic.Pointer[tg.Client] // set by Attach once Telegram is connected

	backfill *jobs.Queue[channelJob]
	catchUp  *jobs.Queue[channelJob]
}

func New(s *store.Store, p *parse.Parser, log *slog.Logger) *Indexer {
	return &Indexer{store: s, parser: p, log: log.With("component", "index")}
}

// Attach gives the indexer the Telegram API; jobs and commands need it.
func (ix *Indexer) Attach(api *tg.Client) { ix.api.Store(api) }

var errNotConnected = errors.New("index: telegram is not connected yet")

func (ix *Indexer) client() (*tg.Client, error) {
	if api := ix.api.Load(); api != nil {
		return api, nil
	}
	return nil, errNotConnected
}

// OnPost handles a live post: it is saved if its channel is indexed.
func (ix *Indexer) OnPost(ctx context.Context, p telegram.Post) error {
	ch, err := ix.store.GetChannel(ctx, p.ChatID)
	if errors.Is(err, store.ErrNotFound) || (err == nil && !ch.Indexed) {
		return nil
	} else if err != nil {
		return err
	}
	if err := ix.Save(ctx, p); err != nil {
		return err
	}
	return ix.store.SeenMessage(ctx, p.ChatID, p.MessageID)
}

// Save parses a post's name and stores it. Posts that aren't video files or archives
// (stickers, photos sent as files, apps) are skipped.
func (ix *Indexer) Save(ctx context.Context, p telegram.Post) error {
	if !p.IsMedia() {
		return nil
	}
	r, err := ix.parser.Parse(ctx, p.FileName, p.Caption)
	if err != nil {
		return err
	}
	var first, last int
	if len(r.Episodes) > 0 {
		first, last = r.Episodes[0], r.Episodes[len(r.Episodes)-1]
		if last == first {
			last = 0
		}
	}
	_, _, err = ix.store.AddRelease(ctx, store.NewRelease{
		ChatID: p.ChatID, MessageID: p.MessageID, DocumentID: p.DocumentID, GroupedID: p.GroupedID,
		PostedAt: p.Date, FileName: p.FileName, Caption: p.Caption, Size: p.Size,
		Duration: durationOf(p.Duration), ParsedFrom: r.Used, Kind: r.Kind, Title: r.Title, Year: r.Year,
		Season: r.Season, Episode: first, EpisodeLast: last, Resolution: r.Resolution, Codec: r.Codec,
		Source: r.Source, Languages: r.Languages, ReleaseGroup: r.Group,
	})
	return err
}

func durationOf(seconds float64) time.Duration { return time.Duration(seconds * float64(time.Second)) }
