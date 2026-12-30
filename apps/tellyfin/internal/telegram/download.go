package telegram

import (
	"context"
	"errors"
	"fmt"
	"os"

	"github.com/gotd/td/telegram/downloader"
	"github.com/gotd/td/telegram/downloader/fileref"
	"github.com/gotd/td/tg"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/fetch"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
)

// partSize is gotd's download part size. A resumed download starts at a multiple of it.
const partSize = 512 << 10

// The Client is the fetch.Fetcher for files in Telegram messages.
var _ fetch.Fetcher = (*Client)(nil)

func (c *Client) Name() string { return "telegram" }

func (c *Client) CanFetch(loc media.Location) bool {
	return loc.Type == media.LocationTelegram && loc.MessageID != 0
}

// Fetch downloads the file of the message at loc into destPath, continuing a partial file.
//
// The message is read again first: it gives the file's current location, and a deleted
// message or a replaced file is fetch.ErrGone. File parts come from Telegram's media
// servers through gotd's file pools (several parts in flight), and an expired file
// reference is refreshed from the message without failing the download.
func (c *Client) Fetch(ctx context.Context, loc media.Location, destPath string, progress fetch.ProgressFunc) (fetch.Result, error) {
	api := c.tg.API()
	peer := c.peerOf(loc)
	doc, err := c.document(ctx, api, peer, loc.MessageID)
	if err != nil {
		return fetch.Result{}, err
	}
	if loc.FileUniqueID != "" && loc.FileUniqueID != fmt.Sprint(doc.ID) {
		return fetch.Result{}, fmt.Errorf("%w: message %d now holds another file", fetch.ErrGone, loc.MessageID)
	}
	var res fetch.Result
	for _, a := range doc.Attributes {
		if a, ok := a.(*tg.DocumentAttributeFilename); ok {
			res.Name = a.FileName
		}
	}

	file := doc.AsInputDocumentFileLocation("") // "" = the file itself, not a thumbnail
	_, err = c.tg.Download(file).
		WithOffset(resumeOffset(destPath, doc.Size)).
		WithSize(doc.Size).
		WithRefresh(fileref.Message(api, peer, loc.MessageID, file)).
		WithProgress(func(done, total int64) { progress(fetch.Progress{Downloaded: done, Total: total}) }).
		ToPath(ctx, destPath)
	if errors.Is(err, downloader.ErrFileNotFound) {
		return res, fmt.Errorf("%w: %v", fetch.ErrGone, err)
	}
	return res, err
}

// peerOf is Saved Messages for your own id, otherwise the channel.
func (c *Client) peerOf(loc media.Location) tg.InputPeerClass {
	if loc.ChatID == c.self {
		return &tg.InputPeerSelf{}
	}
	return &tg.InputPeerChannel{ChannelID: loc.ChatID, AccessHash: loc.AccessHash}
}

// document reads one message and returns its file.
func (c *Client) document(ctx context.Context, api *tg.Client, peer tg.InputPeerClass, msgID int) (*tg.Document, error) {
	ids := []tg.InputMessageClass{&tg.InputMessageID{ID: msgID}}
	var res tg.MessagesMessagesClass
	var err error
	if ch, ok := peer.(*tg.InputPeerChannel); ok {
		res, err = api.ChannelsGetMessages(ctx, &tg.ChannelsGetMessagesRequest{
			Channel: &tg.InputChannel{ChannelID: ch.ChannelID, AccessHash: ch.AccessHash}, ID: ids,
		})
	} else {
		res, err = api.MessagesGetMessages(ctx, ids)
	}
	if err != nil {
		return nil, err
	}
	if mod, ok := res.AsModified(); ok {
		for _, m := range mod.GetMessages() {
			if msg, ok := m.(*tg.Message); ok && msg.ID == msgID {
				if media, ok := msg.Media.(*tg.MessageMediaDocument); ok {
					if doc, ok := media.Document.AsNotEmpty(); ok {
						return doc, nil
					}
				}
			}
		}
	}
	return nil, fmt.Errorf("%w: message %d has no file", fetch.ErrGone, msgID)
}

// resumeOffset is where to continue a partial file: its size, rounded down to a whole part.
func resumeOffset(path string, size int64) int64 {
	st, err := os.Stat(path)
	if err != nil {
		return 0
	}
	n := min(st.Size(), size)
	return n - n%partSize
}
