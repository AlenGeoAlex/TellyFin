package download

import (
	"context"
	"fmt"
	"net/url"
	"path"
	"regexp"
	"strings"
	"time"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/chat"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/fetch"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
)

// linkPattern finds http(s) links in a message.
var linkPattern = regexp.MustCompile(`https?://[^\s<>"']+`)

// Links returns the downloadable links in text as locations: links a file host TellyFin has
// code for claims, and direct links to a video, archive or DLC. Anything else (an IMDb page,
// an article) is left out, so links you only keep in Saved Messages are not downloaded.
// JDownloader, which takes any link, does not count: it is only a last resort for mirrors.
func (d *Downloads) Links(text string) []media.Location {
	var out []media.Location
	seen := map[string]bool{}
	for _, raw := range linkPattern.FindAllString(text, -1) {
		raw = strings.TrimRight(raw, ".,;:!?)]}")
		u, err := url.Parse(raw)
		if err != nil || seen[raw] {
			continue
		}
		seen[raw] = true
		loc := media.Location{Type: media.LocationHost, Host: strings.TrimPrefix(strings.ToLower(u.Hostname()), "www."), URL: raw}
		if f := d.fetcherFor(loc); f == nil || isFallback(f) {
			if !media.IsMediaName(u.Path) {
				continue
			}
			loc = media.Location{Type: media.LocationURL, URL: raw}
		}
		out = append(out, loc)
	}
	return out
}

// DropLinks queues a download for each link in a message you wrote, replying to it with
// their status messages. Each link is its own download: a message with two links is taken
// as two files, not two mirrors of one.
//
// The rest of the message is read for hints (pwd 671, e3), which apply to every link in it.
func (d *Downloads) DropLinks(ctx context.Context, where chat.Chat, msgID int, text string, links []media.Location) error {
	hints := ParseHints(text)
	for _, loc := range links {
		if strings.EqualFold(path.Ext(loc.URL), ".dlc") {
			name, _ := url.PathUnescape(path.Base(loc.URL))
			if err := d.queueContainer(ctx, Container{Name: name, Source: loc, StatusChat: where, ReplyTo: msgID, Hints: hints}, "url:"+loc.URL); err != nil {
				return err
			}
			continue
		}
		info, err := d.describe(ctx, loc)
		if fetch.Skip(err) { // say so now, rather than queue a download that cannot work
			if _, err := d.send.Send(ctx, where, fmt.Sprintf("❌ %s\n%v", loc.URL, err), msgID); err != nil {
				return err
			}
			continue
		}
		name := info.Name
		if name == "" {
			name, _ = url.PathUnescape(path.Base(loc.URL))
		}
		req := Request{Name: name, Size: info.Size, Locations: []media.Location{loc}, StatusChat: where, Hints: hints, Caption: text}
		if err := d.enqueue(ctx, req, msgID, "url:"+loc.URL); err != nil {
			return err
		}
	}
	return nil
}

// describe asks the link's fetcher for the file's name and size, if it can tell without
// downloading. Any failure other than a dead link is ignored: the download will find out.
func (d *Downloads) describe(ctx context.Context, loc media.Location) (fetch.Info, error) {
	desc, ok := d.fetcherFor(loc).(fetch.Describer)
	if !ok {
		return fetch.Info{}, nil
	}
	ctx, cancel := context.WithTimeout(ctx, 20*time.Second)
	defer cancel()
	info, err := desc.Describe(ctx, loc)
	if err != nil && !fetch.Skip(err) {
		d.log.Warn("could not describe link", "url", loc.URL, "err", err)
		return fetch.Info{}, nil
	}
	return info, err
}
