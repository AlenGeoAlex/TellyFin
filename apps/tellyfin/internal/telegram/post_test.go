package telegram

import (
	"testing"

	"github.com/gotd/td/tg"
)

func TestPostFromDocument(t *testing.T) {
	m := &tg.Message{
		ID: 42, Date: 1700000000, Message: "Ep 3 #MalluFlix", GroupedID: 9,
		Media: &tg.MessageMediaDocument{Document: &tg.Document{
			MimeType: "video/x-matroska", Size: 1 << 30,
			Attributes: []tg.DocumentAttributeClass{
				&tg.DocumentAttributeVideo{Duration: 2700},
				&tg.DocumentAttributeFilename{FileName: "Show.S01E03.1080p.Mala.mkv"},
			},
		}},
	}
	m.SetFwdFrom(tg.MessageFwdHeader{FromID: &tg.PeerChannel{ChannelID: 7}, ChannelPost: 100})
	channels := map[int64]*tg.Channel{7: {ID: 7, Title: "Source", Username: "src"}}

	p, ok := postFrom(1, m, channels)
	if !ok {
		t.Fatal("document message was skipped")
	}
	if p.FileName != "Show.S01E03.1080p.Mala.mkv" || !p.Video || p.Duration != 2700 || p.Size != 1<<30 || p.GroupedID != 9 {
		t.Fatalf("post %+v", p)
	}
	if p.Forward == nil || p.Forward.Username != "src" || p.Forward.PostID != 100 {
		t.Fatalf("forward %+v", p.Forward)
	}
}

func TestPostFromSkipsTextAndPhotos(t *testing.T) {
	for _, m := range []*tg.Message{
		{ID: 1, Message: "hello"},
		{ID: 2, Media: &tg.MessageMediaPhoto{}},
	} {
		if _, ok := postFrom(1, m, nil); ok {
			t.Errorf("message %d should be skipped", m.ID)
		}
	}
}

func TestIsMedia(t *testing.T) {
	for _, c := range []struct {
		p    Post
		want bool
	}{
		{Post{FileName: "Dune.2021.mkv"}, true},
		{Post{Video: true, MimeType: "video/mp4"}, true},                 // a video sent without a name
		{Post{FileName: "Dune.part1.rar"}, true},                         // archives and DLCs too
		{Post{Video: true, MimeType: "video/mp4", Sticker: true}, false}, // a GIF
		{Post{MimeType: "video/webm", Sticker: true}, false},             // a video sticker
		{Post{FileName: "app.apk"}, false},
		{Post{FileName: "photo.jpg", MimeType: "image/jpeg"}, false},
	} {
		if got := c.p.IsMedia(); got != c.want {
			t.Errorf("%+v: got %v", c.p, got)
		}
	}
}

func TestPostFromMarksGIFs(t *testing.T) {
	m := &tg.Message{ID: 1, Media: &tg.MessageMediaDocument{Document: &tg.Document{ID: 9, MimeType: "video/mp4",
		Attributes: []tg.DocumentAttributeClass{&tg.DocumentAttributeVideo{}, &tg.DocumentAttributeAnimated{}}}}}
	p, ok := postFrom(1, m, nil)
	if !ok || !p.Sticker || p.IsMedia() {
		t.Fatalf("GIF read as %+v", p)
	}
}
