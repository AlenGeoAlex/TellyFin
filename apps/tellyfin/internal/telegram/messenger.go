package telegram

import (
	"context"
	"crypto/rand"
	"encoding/binary"
	"errors"
	"strings"
	"sync"
	"unicode/utf8"

	"github.com/gotd/td/tg"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/chat"
)

// MaxMessage is Telegram's limit on a message's length, in characters.
const MaxMessage = 4096

// Send posts text to a chat, as a reply when replyTo is not 0, and returns its id.
// It implements chat.Messenger. Text over Telegram's limit is cut short.
func (c *Client) Send(ctx context.Context, to chat.Chat, text string, replyTo int) (int, error) {
	req := &tg.MessagesSendMessageRequest{
		Peer: inputPeer(to), Message: outgoing(text), RandomID: randomID(), NoWebpage: true,
	}
	if replyTo != 0 {
		req.SetReplyTo(&tg.InputReplyToMessage{ReplyToMsgID: replyTo})
	}
	res, err := c.tg.API().MessagesSendMessage(ctx, req)
	if err != nil {
		return 0, err
	}
	id := sentID(res, req.RandomID)
	if id == 0 {
		return 0, errors.New("telegram: sent message has no id")
	}
	if to == chat.SavedMessages {
		c.sent.add(id)
	}
	return id, nil
}

// Edit replaces the text of a message TellyFin sent earlier.
func (c *Client) Edit(ctx context.Context, in chat.Chat, messageID int, text string) error {
	req := &tg.MessagesEditMessageRequest{Peer: inputPeer(in), ID: messageID, NoWebpage: true}
	req.SetMessage(outgoing(text))
	_, err := c.tg.API().MessagesEditMessage(ctx, req)
	return err
}

func inputPeer(c chat.Chat) tg.InputPeerClass {
	if c == chat.SavedMessages {
		return &tg.InputPeerSelf{}
	}
	return &tg.InputPeerChannel{ChannelID: c.ChannelID, AccessHash: c.AccessHash}
}

// sentID finds the id Telegram gave the message sent with randomID.
func sentID(res tg.UpdatesClass, randomID int64) int {
	switch u := res.(type) {
	case *tg.UpdateShortSentMessage:
		return u.ID
	case *tg.Updates:
		for _, upd := range u.Updates {
			if m, ok := upd.(*tg.UpdateMessageID); ok && m.RandomID == randomID {
				return m.ID
			}
		}
	}
	return 0
}

// outgoing makes text safe to post where your commands are read.
// Text starting with "/" gets a prefix: TellyFin's own messages must never look like a
// command, even if their update arrives before Send has recorded the id in sentIDs.
// It is then clipped to Telegram's limit.
func outgoing(text string) string {
	if strings.HasPrefix(strings.TrimSpace(text), "/") {
		text = "ℹ️ " + text
	}
	return clip(text)
}

func clip(text string) string {
	if utf8.RuneCountInString(text) <= MaxMessage {
		return text
	}
	return string([]rune(text)[:MaxMessage-1]) + "…"
}

func randomID() int64 {
	var b [8]byte
	_, _ = rand.Read(b[:])
	return int64(binary.LittleEndian.Uint64(b[:]))
}

// sentIDs remembers the last messages TellyFin sent, so its own replies in Saved Messages
// are not read back as commands you typed. It can miss a reply whose update arrives before
// Send records it; outgoing's prefix is what guarantees a reply never runs as a command.
type sentIDs struct {
	mu  sync.Mutex
	ids []int
}

func (s *sentIDs) add(id int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ids = append(s.ids, id)
	if len(s.ids) > 200 {
		s.ids = s.ids[len(s.ids)-200:]
	}
}

func (s *sentIDs) has(id int) bool {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, v := range s.ids {
		if v == id {
			return true
		}
	}
	return false
}
