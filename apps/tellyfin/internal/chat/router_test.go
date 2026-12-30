package chat

import (
	"context"
	"errors"
	"io"
	"log/slog"
	"reflect"
	"testing"
	"time"

	"github.com/spf13/cobra"
)

func TestArgs(t *testing.T) {
	for text, want := range map[string][]string{
		"/search ocean's eleven": {"search", "ocean's", "eleven"},
		"/Index@me add  @tam":    {"index", "add", "@tam"},
		"hello":                  nil,
		"/":                      nil,
		"🔎 silo: 3 files":        nil, // TellyFin's own replies never parse as commands
	} {
		got, ok := Args(text)
		if ok != (want != nil) || !reflect.DeepEqual(got, want) {
			t.Errorf("%q: got %q", text, got)
		}
	}
}

type fakeMessenger struct{ sent chan string }

func (f fakeMessenger) Send(_ context.Context, _ Chat, text string, _ int) (int, error) {
	f.sent <- text
	return 1, nil
}
func (fakeMessenger) Edit(context.Context, Chat, int, string) error { return nil }

func echo() *cobra.Command {
	return &cobra.Command{
		Use:   "echo <text>",
		Short: "Say it back",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if args[0] == "fail" {
				return errors.New("boom")
			}
			if args[0] != "quiet" {
				cmd.Print(args[0], " ", MessageFrom(cmd.Context()).ID)
			}
			return nil
		},
	}
}

func TestRouterReplies(t *testing.T) {
	m := fakeMessenger{sent: make(chan string, 1)}
	r := NewRouter(m, slog.New(slog.NewTextHandler(io.Discard, nil)))
	r.Add(echo)
	help := "TellyFin commands:\n• /echo <text>: Say it back\n• /help [command]: List the commands, or explain one"
	for text, want := range map[string]string{
		"/echo hi":    "hi 5",
		"/echo fail":  "⚠️ boom",
		"/echo":       "⚠️ accepts 1 arg(s), received 0\n\n/echo <text>\nSay it back",
		"/nope":       "⚠️ unknown command \"nope\" for \"tellyfin\"",
		"/help":       help,
		"/start":      help,
		"/help echo":  "/echo <text>\nSay it back",
		"not a cmd":   "",
		"/echo quiet": "",
	} {
		r.Handle(context.Background(), Message{ID: 5}, text)
		select {
		case got := <-m.sent:
			if got != want {
				t.Errorf("%q: got %q, want %q", text, got, want)
			}
		case <-time.After(time.Second):
			if want != "" {
				t.Errorf("%q: no reply", text)
			}
		}
	}
}
