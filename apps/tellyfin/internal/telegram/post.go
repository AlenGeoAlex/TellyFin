package telegram

import (
	"strings"
	"time"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
	"github.com/gotd/td/tg"
)

// Post is what TellyFin keeps of a channel message with a file: metadata only, never the file.
type Post struct {
	ChatID    int64     `json:"chat_id"`
	MessageID int       `json:"message_id"`
	Date      time.Time `json:"date"`
	Caption   string    `json:"caption,omitempty"`
	FileName  string    `json:"file_name,omitempty"`
	MimeType  string    `json:"mime_type,omitempty"`
	Size      int64     `json:"size"`
	Duration  float64   `json:"duration,omitempty"`
	Video     bool      `json:"video"`
	// Sticker or GIF: Telegram sends both as small videos, but they are never media to keep.
	Sticker bool `json:"sticker,omitempty"`
	// DocumentID stays the same wherever the file is forwarded, so copies are recognized.
	DocumentID int64 `json:"document_id"`
	// GroupedID is shared by the messages of one album (several files sent together).
	GroupedID int64    `json:"grouped_id,omitempty"`
	Forward   *Forward `json:"forward,omitempty"`
}

// Forward is where a forwarded post came from, as far as the original sender lets it show.
type Forward struct {
	ChannelID int64  `json:"channel_id,omitempty"`
	Title     string `json:"title,omitempty"`
	Username  string `json:"username,omitempty"`
	PostID    int    `json:"post_id,omitempty"`
	// FromName is set instead of a channel when the sender hides their account.
	FromName string `json:"from_name,omitempty"`
}

// postFrom turns a message into a Post; ok is false for messages without a document.
func postFrom(chatID int64, m *tg.Message, channels map[int64]*tg.Channel) (Post, bool) {
	media, ok := m.Media.(*tg.MessageMediaDocument)
	if !ok {
		return Post{}, false
	}
	doc, ok := media.Document.AsNotEmpty()
	if !ok {
		return Post{}, false
	}
	p := Post{
		ChatID: chatID, MessageID: m.ID, Date: time.Unix(int64(m.Date), 0).UTC(),
		Caption: m.Message, MimeType: doc.MimeType, Size: doc.Size, GroupedID: m.GroupedID,
		DocumentID: doc.ID,
	}
	for _, a := range doc.Attributes {
		switch a := a.(type) {
		case *tg.DocumentAttributeFilename:
			p.FileName = a.FileName
		case *tg.DocumentAttributeVideo:
			p.Video, p.Duration = true, a.Duration
		case *tg.DocumentAttributeSticker, *tg.DocumentAttributeAnimated:
			p.Sticker = true
		}
	}
	if fwd, ok := m.GetFwdFrom(); ok {
		p.Forward = forwardFrom(fwd, channels)
	}
	return p, true
}

// IsMedia reports whether the post is a video or an archive, not a sticker, GIF, photo or app.
func (p Post) IsMedia() bool {
	if p.Sticker {
		return false
	}
	if p.Video || strings.HasPrefix(p.MimeType, "video/") {
		return true
	}
	return media.IsMediaName(p.FileName)
}

func forwardFrom(fwd tg.MessageFwdHeader, channels map[int64]*tg.Channel) *Forward {
	f := &Forward{FromName: fwd.FromName, PostID: fwd.ChannelPost}
	if peer, ok := fwd.FromID.(*tg.PeerChannel); ok {
		f.ChannelID = peer.ChannelID
		if ch := channels[peer.ChannelID]; ch != nil {
			f.Title, f.Username = ch.Title, ch.Username
		}
	}
	return f
}
