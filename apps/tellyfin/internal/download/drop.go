package download

import (
	"context"
	"fmt"
	"mime"
	"strconv"
	"strings"
	"sync"

	"github.com/spf13/cobra"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/chat"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/store"
)

// DroppedFile is a file to download as soon as it appears: one you sent or forwarded to
// Saved Messages, or one posted in a drop channel.
type DroppedFile struct {
	Chat       chat.Chat // where it was posted; the status is replied under it there
	ChatID     int64     // the channel id, or your own user id for Saved Messages
	MessageID  int
	Name       string
	MimeType   string
	Size       int64
	DocumentID int64
	Caption    string // read for hints: pwd 671, e3, a TMDB link
}

// DropIn queues a dropped file, replying to it with its status message.
func (d *Downloads) DropIn(ctx context.Context, f DroppedFile) error {
	loc := media.Location{Type: media.LocationTelegram, ChatID: f.ChatID, AccessHash: f.Chat.AccessHash,
		MessageID: f.MessageID, FileUniqueID: strconv.FormatInt(f.DocumentID, 10)}
	// The same file posted twice, or in two drop channels, keeps its document id: while one
	// copy is queued or downloading, a second drop is answered with that job, not a second one.
	dedupe := fmt.Sprintf("document:%d", f.DocumentID)
	if f.DocumentID == 0 {
		dedupe = fmt.Sprintf("message:%d:%d", f.ChatID, f.MessageID)
	}
	if strings.HasSuffix(strings.ToLower(f.Name), ".dlc") {
		return d.queueContainer(ctx, Container{Name: f.Name, Source: loc, StatusChat: f.Chat, ReplyTo: f.MessageID,
			Hints: ParseHints(f.Caption)}, dedupe)
	}
	name := f.Name
	if name == "" { // a video sent without a file name
		ext := ".mp4"
		if exts, _ := mime.ExtensionsByType(f.MimeType); len(exts) > 0 {
			ext = exts[0]
		}
		name = fmt.Sprintf("telegram-%d%s", f.MessageID, ext)
	}
	return d.enqueue(ctx, Request{Name: name, Size: f.Size, Locations: []media.Location{loc}, StatusChat: f.Chat,
		Hints: ParseHints(f.Caption), Caption: f.Caption},
		f.MessageID, dedupe)
}

// DropChannel returns the chat of a drop channel; ok is false for any other channel.
// It is called for every channel post, so it reads a set kept in memory.
func (d *Downloads) DropChannel(channelID int64) (chat.Chat, bool) {
	d.drops.mu.RLock()
	defer d.drops.mu.RUnlock()
	hash, ok := d.drops.ids[channelID]
	return chat.Chat{ChannelID: channelID, AccessHash: hash}, ok
}

// LoadDropChannels reads the drop channels from the store; call it once at startup.
func (d *Downloads) LoadDropChannels(ctx context.Context) error {
	list, err := d.store.DropChannels(ctx)
	if err != nil {
		return err
	}
	for _, ch := range list {
		d.drops.set(ch.ID, ch.AccessHash, true)
	}
	return nil
}

// dropChannels is the drop channels' ids and access hashes.
type dropChannels struct {
	mu  sync.RWMutex
	ids map[int64]int64
}

func (c *dropChannels) set(id, hash int64, on bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if on {
		c.ids[id] = hash
	} else {
		delete(c.ids, id)
	}
}

func (d *Downloads) dropCommand() *cobra.Command {
	root := &cobra.Command{
		Use:   "drop",
		Short: "Choose channels whose posted videos and archives are downloaded",
		Long: "Every video or archive posted in a drop channel is downloaded, whoever posted it, and its " +
			"status is replied under the post. You need to be allowed to post there for the status.",
		Args: cobra.NoArgs,
	}
	list := &cobra.Command{
		Use:   "list",
		Short: "Show the drop channels",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			list, err := d.store.DropChannels(cmd.Context())
			if err != nil {
				return err
			}
			if len(list) == 0 {
				cmd.Print("No drop channels yet. Add one with /drop add @channel")
				return nil
			}
			cmd.Print("📥 Drop channels")
			for _, ch := range list {
				cmd.Printf("\n• %s (id %d)", ch.Title, ch.ID)
			}
			return nil
		},
	}
	root.RunE = list.RunE
	root.AddCommand(list, &cobra.Command{
		Use:   "add <@channel | t.me link | id>",
		Short: "Download what is posted in a channel from now on",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			found, err := d.find.LookupChannel(cmd.Context(), args[0])
			if err != nil {
				return err
			}
			ctx := cmd.Context()
			if err := d.store.SaveChannel(ctx, store.Channel{ID: found.ID, AccessHash: found.AccessHash,
				Username: found.Username, Title: found.Title}); err != nil {
				return err
			}
			if err := d.store.SetDropIn(ctx, found.ID, true); err != nil {
				return err
			}
			d.drops.set(found.ID, found.AccessHash, true)
			cmd.Printf("✅ Videos and archives posted in %s from now on are downloaded, with their status replied under them.", found.Title)
			return nil
		},
	}, &cobra.Command{
		Use:   "remove <@channel | id>",
		Short: "Stop downloading from a channel",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			list, err := d.store.DropChannels(cmd.Context())
			if err != nil {
				return err
			}
			ch, ok := store.MatchChannel(list, args[0])
			if !ok {
				return fmt.Errorf("%s is not a drop channel; /drop list shows them", args[0])
			}
			if err := d.store.SetDropIn(cmd.Context(), ch.ID, false); err != nil {
				return err
			}
			d.drops.set(ch.ID, 0, false)
			cmd.Printf("✅ %s is no longer a drop channel. Downloads already queued continue.", ch.Title)
			return nil
		},
	})
	return root
}
