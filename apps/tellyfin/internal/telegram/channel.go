package telegram

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"

	"github.com/gotd/td/tg"
)

// Channel is a channel or group the account can read, with what Telegram needs to address it.
type Channel struct {
	ID         int64
	AccessHash int64
	Title      string
	Username   string
	Broadcast  bool // a channel, as opposed to a group
}

// maxDialogPages bounds how far Channels looks through your chat list (100 chats per page).
const maxDialogPages = 5

// Channels lists the channels and groups in your chat list, newest activity first.
func Channels(ctx context.Context, api *tg.Client) ([]Channel, error) {
	var out []Channel
	seen := map[int64]bool{}
	req := &tg.MessagesGetDialogsRequest{OffsetPeer: &tg.InputPeerEmpty{}, Limit: PageSize}
	for range maxDialogPages {
		res, err := api.MessagesGetDialogs(ctx, req)
		if err != nil {
			return nil, fmt.Errorf("list chats: %w", err)
		}
		page, ok := res.AsModified()
		if !ok {
			return out, nil
		}
		for _, c := range page.GetChats() {
			if ch, ok := c.(*tg.Channel); ok && !seen[ch.ID] {
				seen[ch.ID] = true
				out = append(out, channelOf(ch))
			}
		}
		msgs := page.GetMessages()
		dialogs := page.GetDialogs()
		if len(dialogs) < PageSize || len(msgs) == 0 {
			return out, nil
		}
		last := msgs[len(msgs)-1]
		req.OffsetID, req.OffsetPeer = last.GetID(), &tg.InputPeerEmpty{}
		if m, ok := last.(*tg.Message); ok {
			req.OffsetDate = m.Date
		}
		if err := Sleep(ctx, PagePause); err != nil {
			return nil, err
		}
	}
	return out, nil
}

// FindChannel resolves "@name", "https://t.me/name" or a numeric ID from Channels.
// A username costs one lookup, which Telegram limits strictly, so callers should keep the result.
func FindChannel(ctx context.Context, api *tg.Client, ref string) (Channel, error) {
	ref = strings.TrimSpace(ref)
	if id, err := strconv.ParseInt(strings.TrimPrefix(ref, "-100"), 10, 64); err == nil {
		list, err := Channels(ctx, api)
		if err != nil {
			return Channel{}, err
		}
		for _, ch := range list {
			if ch.ID == id {
				return ch, nil
			}
		}
		return Channel{}, fmt.Errorf("channel %d is not in your chat list", id)
	}

	name := strings.TrimPrefix(strings.TrimPrefix(strings.TrimPrefix(ref, "https://"), "t.me/"), "@")
	res, err := api.ContactsResolveUsername(ctx, &tg.ContactsResolveUsernameRequest{Username: name})
	if err != nil {
		return Channel{}, fmt.Errorf("look up @%s: %w", name, err)
	}
	for _, c := range res.Chats {
		if ch, ok := c.(*tg.Channel); ok {
			return channelOf(ch), nil
		}
	}
	return Channel{}, errors.New("@" + name + " is not a channel or group")
}

func channelOf(ch *tg.Channel) Channel {
	return Channel{ID: ch.ID, AccessHash: ch.AccessHash, Title: ch.Title, Username: ch.Username, Broadcast: ch.Broadcast}
}

// LookupChannel is FindChannel on the connected client.
func (c *Client) LookupChannel(ctx context.Context, ref string) (Channel, error) {
	return FindChannel(ctx, c.tg.API(), ref)
}
