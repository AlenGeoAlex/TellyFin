package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"

	"github.com/gotd/td/tg"
	"github.com/spf13/cobra"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/config"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/telegram"
)

// peekCommand is a read-only look at a channel without indexing it. Only metadata is saved
// (file name, caption, size, forward origin); nothing is downloaded or marked read.
func peekCommand(e *env) *cobra.Command {
	var list bool
	var limit int
	cmd := &cobra.Command{
		Use:   "peek (--list | [--limit N] <@channel | t.me link | id>)",
		Short: "List your channels, or save a channel's recent file posts to DATA_DIR/peek-<id>.jsonl",
		Args: func(cmd *cobra.Command, args []string) error {
			if list {
				return cobra.NoArgs(cmd, args)
			}
			return cobra.ExactArgs(1)(cmd, args)
		},
		RunE: func(cmd *cobra.Command, args []string) error {
			ref := ""
			if len(args) == 1 {
				ref = args[0]
			}
			return peek(cmd.Context(), e.cfg, e.log, list, limit, ref)
		},
	}
	cmd.Flags().BoolVar(&list, "list", false, "list your channels and groups")
	cmd.Flags().IntVar(&limit, "limit", 300, "how many recent messages to read")
	return cmd
}

func peek(ctx context.Context, cfg config.Config, log *slog.Logger, list bool, limit int, ref string) error {
	tgc := telegram.New(cfg, version, log, nil)
	return tgc.Run(ctx, func(ctx context.Context, api *tg.Client) error {
		if list {
			return printChannels(ctx, api)
		}
		return savePosts(ctx, api, cfg.DataDir, ref, limit)
	})
}

func printChannels(ctx context.Context, api *tg.Client) error {
	chans, err := telegram.Channels(ctx, api)
	if err != nil {
		return err
	}
	for _, ch := range chans {
		kind := "group  "
		if ch.Broadcast {
			kind = "channel"
		}
		name := ""
		if ch.Username != "" {
			name = " @" + ch.Username
		}
		fmt.Printf("%-14d %s  %s%s\n", ch.ID, kind, ch.Title, name)
	}
	return nil
}

func savePosts(ctx context.Context, api *tg.Client, dataDir, ref string, limit int) error {
	ch, err := telegram.FindChannel(ctx, api, ref)
	if err != nil {
		return err
	}
	path := filepath.Join(dataDir, fmt.Sprintf("peek-%d.jsonl", ch.ID))
	f, err := os.OpenFile(path, os.O_CREATE|os.O_TRUNC|os.O_WRONLY, 0o600)
	if err != nil {
		return err
	}
	defer f.Close()

	fmt.Printf("Reading up to %d messages of %q, one page of %d every %s...\n",
		limit, ch.Title, telegram.PageSize, telegram.PagePause)
	enc, n := json.NewEncoder(f), 0
	err = telegram.History(ctx, api, ch, limit, func(p telegram.Post) error {
		n++
		return enc.Encode(p)
	})
	if err != nil {
		return err
	}
	fmt.Printf("Saved %d file posts to %s\n", n, path)
	return nil
}
