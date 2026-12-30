package telegram

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/gotd/td/tg"
)

const (
	// PageSize is Telegram's maximum for one history request.
	PageSize = 100
	// PagePause is the wait between history pages, so reading a channel stays slow and steady.
	PagePause = 2 * time.Second
)

// Page is one page of a channel's history, newest message first.
type Page struct {
	Posts []Post // the messages that carry a file
	// Lowest is the smallest message id on the page; the next older page starts below it.
	Lowest int
	// Highest is the largest message id on the page.
	Highest int
	// End is true when there is nothing older (or nothing newer than minID).
	End bool
}

// ReadPage reads up to PageSize messages below offsetID (0 means from the newest) and above
// minID (0 means no lower bound). It only reads: nothing is marked as read or downloaded.
func ReadPage(ctx context.Context, api *tg.Client, ch Channel, offsetID, minID int) (Page, error) {
	res, err := api.MessagesGetHistory(ctx, &tg.MessagesGetHistoryRequest{
		Peer:     &tg.InputPeerChannel{ChannelID: ch.ID, AccessHash: ch.AccessHash},
		OffsetID: offsetID, MinID: minID, Limit: PageSize,
	})
	if err != nil {
		return Page{}, fmt.Errorf("read history of %s: %w", ch.Title, err)
	}
	page, ok := res.AsModified()
	if !ok {
		return Page{}, errors.New("telegram returned no messages object")
	}
	msgs := page.GetMessages()
	out := Page{End: len(msgs) < PageSize}
	channels := channelsByID(page.GetChats())
	for _, mc := range msgs {
		id := mc.GetID()
		if out.Lowest == 0 || id < out.Lowest {
			out.Lowest = id
		}
		out.Highest = max(out.Highest, id)
		if m, ok := mc.(*tg.Message); ok {
			if p, ok := postFrom(ch.ID, m, channels); ok {
				out.Posts = append(out.Posts, p)
			}
		}
	}
	return out, nil
}

// History reads a channel from its newest message backwards, one page every PagePause, and
// calls fn for every post with a file until about limit messages are read or the first
// message is reached.
func History(ctx context.Context, api *tg.Client, ch Channel, limit int, fn func(Post) error) error {
	offset := 0
	for read := 0; read < limit; read += PageSize {
		page, err := ReadPage(ctx, api, ch, offset, 0)
		if err != nil {
			return err
		}
		for _, p := range page.Posts {
			if err := fn(p); err != nil {
				return err
			}
		}
		if page.End {
			return nil
		}
		offset = page.Lowest
		if err := Sleep(ctx, PagePause); err != nil {
			return err
		}
	}
	return nil
}

func channelsByID(chats []tg.ChatClass) map[int64]*tg.Channel {
	out := map[int64]*tg.Channel{}
	for _, c := range chats {
		if ch, ok := c.(*tg.Channel); ok {
			out[ch.ID] = ch
		}
	}
	return out
}

// Sleep waits d, or less if ctx ends.
func Sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
