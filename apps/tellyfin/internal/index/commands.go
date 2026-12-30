package index

import (
	"context"
	"fmt"
	"strings"

	"github.com/spf13/cobra"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/chat"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/store"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/telegram"
)

// Commands returns the chat commands of the index.
func (ix *Indexer) Commands() []chat.Command {
	return []chat.Command{indexCommand{ix}.cobra, searchCommand{ix}.cobra}
}

// indexCommand opts channels in and out: /index add|list|remove.
type indexCommand struct{ ix *Indexer }

func (c indexCommand) cobra() *cobra.Command {
	list := &cobra.Command{
		Use:   "list",
		Short: "Show indexed channels and how far their history is read",
		Args:  cobra.NoArgs,
		RunE:  answer(func(ctx context.Context, _ []string) (string, error) { return c.list(ctx) }),
	}
	root := &cobra.Command{
		Use:   "index",
		Short: "Choose which channels are indexed",
		Args:  cobra.NoArgs,
		RunE:  list.RunE, // plain /index lists
	}
	root.AddCommand(list, &cobra.Command{
		Use:   "add <@channel | t.me link | id>",
		Short: "Index a channel: new posts now, its history in the background",
		Args:  cobra.ExactArgs(1),
		RunE:  answer(func(ctx context.Context, args []string) (string, error) { return c.add(ctx, args[0]) }),
	}, &cobra.Command{
		Use:   "remove <@channel | id>",
		Short: "Stop indexing a channel; its files stay searchable",
		Args:  cobra.ExactArgs(1),
		RunE:  answer(func(ctx context.Context, args []string) (string, error) { return c.remove(ctx, args[0]) }),
	})
	return root
}

// answer adapts a function that returns its reply text to a cobra RunE.
func answer(f func(ctx context.Context, args []string) (string, error)) func(*cobra.Command, []string) error {
	return func(cmd *cobra.Command, args []string) error {
		out, err := f(cmd.Context(), args)
		if err != nil {
			return err
		}
		cmd.Print(out)
		return nil
	}
}

func (c indexCommand) add(ctx context.Context, ref string) (string, error) {
	api, err := c.ix.client()
	if err != nil {
		return "", err
	}
	found, err := telegram.FindChannel(ctx, api, ref)
	if err != nil {
		return "", err
	}
	if err := c.ix.store.SaveChannel(ctx, store.Channel{ID: found.ID, AccessHash: found.AccessHash,
		Username: found.Username, Title: found.Title}); err != nil {
		return "", err
	}
	if err := c.ix.store.SetIndexed(ctx, found.ID, true); err != nil {
		return "", err
	}
	ch, err := c.ix.store.GetChannel(ctx, found.ID)
	if err != nil {
		return "", err
	}
	if ch.BackfillDone {
		return fmt.Sprintf("✅ Indexing %s again. Its history was read before, so only new posts are added.", ch.Title), nil
	}
	if err := c.ix.queueBackfill(ctx, ch.ID); err != nil {
		return "", err
	}
	return fmt.Sprintf("✅ Indexing %s. New posts are added as they arrive; its history is read in the "+
		"background at %d messages every %s (about %d minutes per 10,000 messages).",
		ch.Title, telegram.PageSize, telegram.PagePause, 10_000/telegram.PageSize*int(telegram.PagePause.Seconds())/60), nil
}

func (c indexCommand) remove(ctx context.Context, ref string) (string, error) {
	list, err := c.ix.store.IndexedChannels(ctx)
	if err != nil {
		return "", err
	}
	ch, ok := store.MatchChannel(list, ref)
	if !ok {
		return "", fmt.Errorf("%s is not an indexed channel; /index list shows them", ref)
	}
	if err := c.ix.store.SetIndexed(ctx, ch.ID, false); err != nil {
		return "", err
	}
	return fmt.Sprintf("✅ Stopped indexing %s. Its %d files stay searchable.", ch.Title, ch.Releases), nil
}

func (c indexCommand) list(ctx context.Context) (string, error) {
	list, err := c.ix.store.IndexedChannels(ctx)
	if err != nil {
		return "", err
	}
	if len(list) == 0 {
		return "No channels are indexed yet. Add one with /index add @channel", nil
	}
	var b strings.Builder
	b.WriteString("📚 Indexed channels\n")
	for _, ch := range list {
		state := "history read"
		if !ch.BackfillDone {
			state = "reading history"
			if ch.BackfillCursor > 0 {
				state += fmt.Sprintf(", at message %d", ch.BackfillCursor)
			}
		}
		name := ch.Title
		if ch.Username != "" {
			name += " @" + ch.Username
		}
		fmt.Fprintf(&b, "\n• %s (id %d): %d files, %s", name, ch.ID, ch.Releases, state)
	}
	return b.String(), nil
}
