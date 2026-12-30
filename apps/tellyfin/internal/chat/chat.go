// Package chat defines how you talk to TellyFin through the userbot: commands you send,
// and messages TellyFin sends back (replies, notifications, live status that is edited in place).
//
// Commands are cobra commands, the same library as the tellyfin CLI: cobra parses the
// arguments, checks them, and writes usage and /help. A command writes its answer to
// cmd.OutOrStdout() and returns an error to report a failure. A command that writes
// nothing and succeeds gets no reply.
package chat

import (
	"context"

	"github.com/spf13/cobra"
)

// Command builds one top-level chat command. It is a constructor because cobra commands
// keep parsed flags in themselves: every message gets a fresh command tree, so two
// messages handled at once never share state.
type Command func() *cobra.Command

// Message is the message that carried a command.
type Message struct {
	ID int
	// ReplyTo is the message the command replied to, 0 if none (e.g. /retry as a reply to a status message).
	ReplyTo int
}

type messageKey struct{}

// WithMessage returns ctx carrying the message a command came in, for MessageFrom.
func WithMessage(ctx context.Context, m Message) context.Context {
	return context.WithValue(ctx, messageKey{}, m)
}

// MessageFrom returns the message that carried the running command.
func MessageFrom(ctx context.Context) Message {
	m, _ := ctx.Value(messageKey{}).(Message)
	return m
}

// Chat is where a message is posted: your Saved Messages (the zero Chat), or a channel,
// such as a drop channel where download status is replied under the dropped file.
type Chat struct {
	ChannelID  int64 `json:"channel_id,omitempty"`
	AccessHash int64 `json:"access_hash,omitempty"`
}

// SavedMessages is your chat with yourself, where commands are typed and answered.
var SavedMessages = Chat{}

// Messenger posts TellyFin's messages.
type Messenger interface {
	// Send posts a new message, as a reply when replyTo is not 0, and returns its id.
	Send(ctx context.Context, to Chat, text string, replyTo int) (messageID int, err error)
	// Edit replaces the text of a message sent earlier; used for live status.
	Edit(ctx context.Context, in Chat, messageID int, text string) error
}
