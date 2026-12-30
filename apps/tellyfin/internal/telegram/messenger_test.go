package telegram

import (
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/chat"
)

// TellyFin posts in the chat your commands are read from, so nothing it sends may parse as one.
func TestOutgoingIsNeverACommand(t *testing.T) {
	for _, text := range []string{
		"/index\nChoose which channels are indexed", // /help index
		"  /search silo",
		"🔎 silo: 3 files",
		"⚠️ unknown command \"nope\"",
	} {
		out := outgoing(text)
		if _, isCmd := chat.Args(out); isCmd {
			t.Errorf("%q is sent as %q, which reads as a command", text, out)
		}
		if !strings.Contains(out, strings.TrimSpace(text)) {
			t.Errorf("%q lost text: %q", text, out)
		}
	}
	if out := outgoing("/" + strings.Repeat("x", 5000)); utf8.RuneCountInString(out) != MaxMessage {
		t.Errorf("long text is %d characters", utf8.RuneCountInString(out))
	}
}
