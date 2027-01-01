package main

import (
	"context"
	"errors"
	"fmt"
	"log/slog"
	"strings"

	"github.com/gotd/td/tg"
	"github.com/spf13/cobra"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/chat"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/config"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/download"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/fetch"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/hosts"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/identify"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/index"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/jdownloader"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/jobs"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/library"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/metadata/tmdb"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/parse"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/store"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/telegram"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/web"
)

func runCommand(e *env) *cobra.Command {
	return &cobra.Command{
		Use:   "run",
		Short: "Run the bot (the default)",
		Args:  cobra.NoArgs,
		RunE:  func(cmd *cobra.Command, _ []string) error { return serve(cmd.Context(), e.cfg, e.log) },
	}
}

// serve runs the bot until SIGINT or SIGTERM. If any part stops with an error (for example
// the Telegram session was ended), everything shuts down and the process exits non-zero.
func serve(ctx context.Context, cfg config.Config, log *slog.Logger) error {
	log.Info("starting", "version", version, "config", cfg)

	db, err := store.Open(ctx, cfg.DatabasePath())
	if err != nil {
		return fmt.Errorf("database: %w", err)
	}
	defer db.Close()
	log.Info("database ready", "path", cfg.DatabasePath()) // our tables and River's

	parser := parse.New(cfg.Python, log)
	defer parser.Close()
	if _, err := parser.Parse(ctx, "Check.2024.1080p.mkv", ""); err != nil { // fail now, not on the first post
		return err
	}

	indexer := index.New(db, parser, log)
	var router *chat.Router
	var downloads *download.Downloads
	var files *library.Library
	// answer takes a reply to one of TellyFin's messages: if that message asked a question,
	// the reply answers it and answer returns true.
	answer := func(ctx context.Context, where chat.Chat, replyTo int, text string) (bool, error) {
		p, ok, err := db.Answered(ctx, where.ChannelID, replyTo)
		switch {
		case err != nil || !ok:
			return false, err
		case download.Asks(p.Kind):
			return true, downloads.Answer(ctx, p, text)
		case library.Asks(p.Kind):
			return true, files.Answer(ctx, p, text)
		}
		return true, fmt.Errorf("unknown question %q", p.Kind)
	}
	// dropIn queues a file to download. Like commands, it runs on its own goroutine so it
	// never holds up incoming updates.
	dropIn := func(ctx context.Context, where chat.Chat, f telegram.Post) {
		file := download.DroppedFile{Chat: where, ChatID: f.ChatID, MessageID: f.MessageID,
			Name: f.FileName, MimeType: f.MimeType, Size: f.Size, DocumentID: f.DocumentID, Caption: f.Caption}
		go func() {
			if err := downloads.DropIn(context.WithoutCancel(ctx), file); err != nil {
				log.Error("drop-in failed", "chat", f.ChatID, "message", f.MessageID, "err", err)
			}
		}()
	}
	tgc := telegram.New(cfg, version, log, &telegram.Handlers{
		ChannelPost: func(ctx context.Context, p telegram.Post) error {
			if where, ok := downloads.DropChannel(p.ChatID); ok && p.IsMedia() {
				dropIn(ctx, where, p)
			}
			return indexer.OnPost(ctx, p) // a channel can be both a drop channel and indexed
		},
		OwnMessage: func(ctx context.Context, m telegram.OwnMessage) error {
			if m.File != nil { // a file you sent or forwarded to Saved Messages
				if m.File.IsMedia() { // GIFs, stickers, photos and apps are left alone
					dropIn(ctx, chat.SavedMessages, *m.File)
				}
				return nil
			}
			if links := downloads.Links(m.Text); len(links) > 0 && !strings.HasPrefix(m.Text, "/") {
				go func() { // links to file hosts or files: download them
					if err := downloads.DropLinks(context.WithoutCancel(ctx), chat.SavedMessages, m.ID, m.Text, links); err != nil {
						log.Error("link drop-in failed", "message", m.ID, "err", err)
					}
				}()
				return nil
			}
			if m.ReplyTo != 0 && !strings.HasPrefix(m.Text, "/") { // an answer to a question TellyFin asked?
				if answered, err := answer(ctx, chat.SavedMessages, m.ReplyTo, m.Text); answered || err != nil {
					return err
				}
			}
			router.Handle(ctx, chat.Message{ID: m.ID, ReplyTo: m.ReplyTo}, m.Text)
			return nil
		},
		ChannelReply: func(ctx context.Context, r telegram.Reply) {
			if where, ok := downloads.DropChannel(r.ChatID); ok { // friends answer in a drop channel
				if _, err := answer(ctx, where, r.ReplyTo, r.Text); err != nil {
					log.Error("answer failed", "channel", r.ChatID, "message", r.ID, "err", err)
				}
			}
		},
		ChannelGap: indexer.OnGap,
	})
	// tgc sends messages, finds channels and is the Telegram fetcher. Direct takes plain URLs;
	// JDownloader, when set up, takes host links nothing else can.
	fetchers := []fetch.Fetcher{tgc, hosts.NewPixeldrain(cfg.Hosts.PixeldrainAPIKey),
		hosts.NewFileKeeper(cfg.Hosts.FileKeeperAPIKey), hosts.NewDirect()}
	var jd *jdownloader.Client
	shared := jdownloader.Folder{Local: cfg.JD.Shared, Container: cfg.JD.SharedInJD}
	if cfg.JD.URL != "" {
		jd = jdownloader.NewClient(cfg.JD.URL)
		fetchers = append(fetchers, jdownloader.NewFetcher(jd, shared))
	}
	downloads = download.New(cfg.Download, db, tgc, tgc, log, fetchers...)
	downloads.UseParser(parser) // picks episodes out of packs
	if jd != nil {
		downloads.UseDLC(jdownloader.NewDLC(jd, shared))
	}
	files, jellyfin, err := newLibrary(cfg, db, parser, tgc, log)
	if err != nil {
		return err
	}
	downloads.UseLibrary(files)
	downloads.UseGroups(files)
	go jellyfin.Run(ctx)
	if err := downloads.LoadDropChannels(ctx); err != nil {
		return fmt.Errorf("drop channels: %w", err)
	}
	router = chat.NewRouter(tgc, log)
	router.Add(indexer.Commands()...)
	router.Add(downloads.Commands()...)
	router.Add(files.Commands()...)

	runner := jobs.NewRunner(db, log, jobs.Options{})
	indexer.Register(runner)
	downloads.Register(runner)
	files.Register(runner)

	if cfg.HTTP.Addr != "" { // the index page and /healthz
		site, err := web.New(web.Deps{Store: db, Catalog: indexer, Download: downloads, Jobs: runner,
			Healthy: func() error {
				if !tgc.Connected() {
					return errors.New("not connected to Telegram")
				}
				return nil
			}}, log)
		if err != nil {
			return err
		}
		go func() {
			if err := site.Run(ctx, cfg.HTTP.Addr); err != nil {
				log.Error("index page stopped", "addr", cfg.HTTP.Addr, "err", err)
			}
		}()
	}

	// Jobs run only while Telegram is connected, since nearly all of them need it.
	err = tgc.Run(ctx, func(ctx context.Context, api *tg.Client) error {
		indexer.Attach(api)
		if err := indexer.Resume(ctx); err != nil {
			return fmt.Errorf("resume indexing: %w", err)
		}
		// Runner.Run blocks until shutdown, then gives running jobs up to 30 seconds to return;
		// interrupted jobs go back to the queue.
		return runner.Run(ctx)
	})
	if err != nil {
		return err
	}
	log.Info("stopped")
	return nil
}

// newLibrary builds the file job: identification (guessit, then TMDB when there is a key,
// else the parsed name as it is), the library folder and Jellyfin's scans.
func newLibrary(cfg config.Config, db *store.Store, parser *parse.Parser, send chat.Messenger, log *slog.Logger) (*library.Library, *library.Jellyfin, error) {
	langs, err := library.LoadLanguages(cfg.Library.LanguagesPath)
	if err != nil {
		return nil, nil, fmt.Errorf("LANGUAGE_JSON_PATH: %w", err)
	}
	tmpl := library.Templates{Movie: cfg.Library.MoviePath, Series: cfg.Library.SeriesPath, Languages: langs}
	if err := tmpl.Check(); err != nil {
		return nil, nil, err
	}
	// TellyFin's own folders may sit inside the library (on its disk, so filing is a move):
	// a .ignore file keeps Jellyfin from scanning half-downloaded files and archive parts.
	for _, dir := range []string{cfg.Download.Dir, cfg.JD.Shared} {
		if library.Inside(cfg.Library.Root, dir) {
			if err := library.HideFromJellyfin(dir); err != nil {
				return nil, nil, err
			}
		}
	}
	// The first step that is sure wins: a link you gave, the open group's show, a name
	// learned before, then a scored TMDB search.
	var titles *tmdb.TMDB
	steps := []identify.Step{identify.Parser{P: parser}}
	if cfg.Library.TMDBAPIKey != "" {
		t, err := tmdb.New(cfg.Library.TMDBAPIKey)
		if err != nil {
			return nil, nil, err
		}
		titles = t
		steps = append(steps, identify.Explicit{Provider: t}, identify.Group{Aliases: db}, identify.Alias{Aliases: db},
			identify.Search{Provider: t})
	} else {
		log.Warn("TMDB_API_KEY is not set: files are named by their parsed title, unchecked")
		steps = append(steps, identify.Group{Aliases: db}, identify.Alias{Aliases: db}, identify.NameOnly{})
	}
	jellyfin := library.NewJellyfin(cfg.Library.JellyfinURL, cfg.Library.JellyfinAPIKey, log)
	files := library.New(cfg.Library.Root, tmpl, identify.NewChain(steps...).Learning(db), db, send, jellyfin, log)
	if titles != nil {
		files.UseTitles(titles)
	}
	return files, jellyfin, nil
}
