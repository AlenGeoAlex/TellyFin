package telegram

import (
	"context"

	"github.com/gotd/log/logslog"
	"github.com/gotd/td/telegram/updates"
	"github.com/gotd/td/tg"
)

// Handlers receive what TellyFin listens for. Each may be nil.
type Handlers struct {
	// ChannelPost is a new message with a file in any channel or group you are in;
	// the receiver decides whether that channel is indexed.
	ChannelPost func(ctx context.Context, p Post) error
	// OwnMessage is a message you wrote or forwarded to Saved Messages, where commands are
	// typed and files are dropped in.
	OwnMessage func(ctx context.Context, m OwnMessage) error
	// ChannelReply is a text message in a channel or group that replies to another message:
	// how someone answers a question TellyFin asked there.
	ChannelReply func(ctx context.Context, r Reply)
	// ChannelGap means updates of a channel were lost (Telegram said the gap is too long);
	// the receiver should catch up from the channel's history.
	ChannelGap func(channelID int64)
}

// OwnMessage is a message you sent to Saved Messages.
type OwnMessage struct {
	ID      int
	Text    string // the text, or a file's caption
	ReplyTo int
	File    *Post // the file, if the message has one
}

// Reply is a text message replying to another.
type Reply struct {
	ChatID  int64
	ID      int
	ReplyTo int
	Text    string
}

// newUpdates builds gotd's updates manager. It keeps its state in a file, so after a restart
// it asks Telegram for what was missed instead of starting blind.
func (c *Client) newUpdates(statePath string) *updates.Manager {
	d := tg.NewUpdateDispatcher()
	d.OnNewChannelMessage(c.onChannelMessage)
	d.OnNewMessage(c.onMessage)
	storage := updates.NewFileStorage(statePath)
	return updates.New(updates.Config{
		Handler:      d,
		Storage:      storage,
		AccessHasher: storage,
		Logger:       logslog.New(c.log.With("source", "gotd-updates")),
		OnChannelGap: func(gap updates.ChannelGap) {
			c.log.Warn("missed updates of a channel, catching up from history", "channel", gap.ChannelID)
			if c.on.ChannelGap != nil {
				c.on.ChannelGap(gap.ChannelID)
			}
		},
	})
}

func (c *Client) onChannelMessage(ctx context.Context, e tg.Entities, u *tg.UpdateNewChannelMessage) error {
	m, ok := u.Message.(*tg.Message)
	if !ok || c.on.ChannelPost == nil {
		return nil
	}
	peer, ok := m.PeerID.(*tg.PeerChannel)
	if !ok {
		return nil
	}
	if p, ok := postFrom(peer.ChannelID, m, e.Channels); ok {
		if err := c.on.ChannelPost(ctx, p); err != nil {
			c.log.Error("handle channel post", "channel", peer.ChannelID, "message", m.ID, "err", err)
		}
		return nil
	}
	if r, ok := m.ReplyTo.(*tg.MessageReplyHeader); ok && m.Message != "" && c.on.ChannelReply != nil && !m.Out {
		c.on.ChannelReply(ctx, Reply{ChatID: peer.ChannelID, ID: m.ID, ReplyTo: r.ReplyToMsgID, Text: m.Message})
	}
	return nil
}

func (c *Client) onMessage(ctx context.Context, _ tg.Entities, u *tg.UpdateNewMessage) error {
	m, ok := u.Message.(*tg.Message)
	// No m.Out check: only you can write to Saved Messages, and a forward into it may not
	// count as outgoing.
	if !ok || c.on.OwnMessage == nil || c.sent.has(m.ID) {
		return nil
	}
	if peer, ok := m.PeerID.(*tg.PeerUser); !ok || peer.UserID != c.self {
		return nil // only Saved Messages (a chat with yourself) carries commands and drop-ins
	}
	own := OwnMessage{ID: m.ID, Text: m.Message}
	if p, ok := postFrom(c.self, m, nil); ok {
		own.File = &p
	}
	if r, ok := m.ReplyTo.(*tg.MessageReplyHeader); ok {
		own.ReplyTo = r.ReplyToMsgID
	}
	if err := c.on.OwnMessage(ctx, own); err != nil {
		c.log.Error("handle own message", "message", m.ID, "err", err)
	}
	return nil
}
