package library

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/chat"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/identify"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/store"
)

// A group (/group Dark) settles the show once: every video you send to Saved Messages while
// it is open is an episode of it, and only the episode number is read from the name. A file
// whose name clearly names another title is asked about instead. /undo takes a file out.

// GroupIdle is how long a group stays open without a file.
const GroupIdle = 30 * time.Minute

// GroupRef is a file's place in a group.
type GroupRef struct {
	ID int64 `json:"id"`
	N  int   `json:"n"`
}

// Tag adds a file you sent to the open group, if there is one, and returns its place and
// a line for its status message.
func (l *Library) Tag(ctx context.Context, messageID int, name string) (GroupRef, string, bool, error) {
	g, ok, err := l.store.LatestGroup(ctx, GroupIdle)
	if err != nil || !ok || g.Closed {
		return GroupRef{}, "", false, err
	}
	n, err := l.store.AddToGroup(ctx, g.ID, name, messageID)
	if err != nil {
		return GroupRef{}, "", false, err
	}
	return GroupRef{ID: g.ID, N: n}, fmt.Sprintf("📎 %s · group file %d · reply /undo to take it out", titleLabel(g.Title), n), true, nil
}

// Queued records a group file's download job and status message, so /undo can find them.
func (l *Library) Queued(ctx context.Context, ref GroupRef, jobID int64, statusID int) error {
	return l.store.GroupFileQueued(ctx, ref.ID, ref.N, jobID, statusID)
}

// Untag takes a file back out of its group before anything started (a duplicate drop).
func (l *Library) Untag(ctx context.Context, ref GroupRef) error {
	return l.store.SetGroupFile(ctx, ref.ID, ref.N, "removed", "")
}

var errLeftGroup = errors.New("taken out of its group")

// groupHints fills in the group's show for a file still in its group. It returns
// errLeftGroup for a file taken out with /undo (to be deleted), and member false for one
// not in a group or left to be identified on its own.
func (l *Library) groupHints(ctx context.Context, r Request, h *identify.Hints) (member bool, err error) {
	if r.Group.ID == 0 {
		return false, nil
	}
	f, ok, err := l.store.GroupFile(ctx, r.Group.ID, r.Group.N)
	switch {
	case err != nil:
		return false, err
	case !ok || f.State == "alone":
		return false, nil
	case f.State == "removed":
		return false, errLeftGroup
	}
	t, err := l.store.GroupTitle(ctx, r.Group.ID)
	if err != nil {
		return false, err
	}
	h.Group, h.GroupConfirmed = &t, r.Confirmed
	return true, nil
}

// Commands are /group, /undo and /alias.
func (l *Library) Commands() []chat.Command {
	return []chat.Command{l.groupCommand, l.undoCommand, l.aliasCommand}
}

func (l *Library) groupCommand() *cobra.Command {
	c := &cobra.Command{
		Use:   "group <show name or TMDB/IMDb link>",
		Short: "Open a group: the videos you send next are episodes of this show",
		Long: "Opens a group for a show (\"Dark\", \"Dark 2017\" or its TMDB link). Videos you send while it is open\n" +
			"are filed as its episodes. It closes with /group done, or after 30 minutes without a file.",
		DisableFlagParsing: true,
		Args:               cobra.ArbitraryArgs, // a show's name; done, show and remove are subcommands
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 0 {
				return l.showGroup(cmd)
			}
			return l.openGroup(cmd.Context(), strings.Join(args, " "))
		},
	}
	c.AddCommand(&cobra.Command{
		Use: "done", Short: "Close the open group", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			if err := l.store.CloseGroup(cmd.Context()); err != nil {
				return err
			}
			cmd.Print("📎 Group closed.")
			return nil
		},
	}, &cobra.Command{
		Use: "show", Short: "List the files of the last group", Args: cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error { return l.showGroup(cmd) },
	}, &cobra.Command{
		Use:   "remove <n> [alone]",
		Short: "Take file n out of the last group: deleted, or with alone identified on its own",
		Args:  cobra.RangeArgs(1, 2),
		RunE: func(cmd *cobra.Command, args []string) error {
			n, err := strconv.Atoi(strings.TrimPrefix(args[0], "#"))
			if err != nil {
				return fmt.Errorf("%q is not a file number", args[0])
			}
			g, ok, err := l.store.LatestGroup(cmd.Context(), GroupIdle)
			if err != nil || !ok {
				return cmp.Or(err, errors.New("there is no group"))
			}
			f, ok, err := l.store.GroupFile(cmd.Context(), g.ID, n)
			if err != nil || !ok {
				return cmp.Or(err, fmt.Errorf("the group has no file %d", n))
			}
			return l.undo(cmd, f, len(args) == 2 && args[1] == "alone")
		},
	})
	return c
}

func (l *Library) undoCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "undo [alone]",
		Short: "Take a file out of its group: reply to its status message, or the last file",
		Long: "Reply /undo to a group file's status message (alone, the last file sent) to take it out of the group:\n" +
			"its download is cancelled, or the filed file deleted. /undo alone identifies it on its own instead.",
		Args: cobra.MaximumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			if len(args) == 1 && args[0] != "alone" {
				return fmt.Errorf("/undo takes only \"alone\", not %q", args[0])
			}
			ctx := cmd.Context()
			var f store.GroupFile
			var ok bool
			var err error
			if reply := chat.MessageFrom(ctx).ReplyTo; reply != 0 {
				f, ok, err = l.store.GroupFileByMessage(ctx, reply)
			} else {
				f, ok, err = l.store.LastGroupFile(ctx)
			}
			if err != nil || !ok {
				return cmp.Or(err, errors.New("that is not a file in a group"))
			}
			return l.undo(cmd, f, len(args) == 1)
		},
	}
}

// undo takes a file out of its group. Without alone it is dropped: its download cancelled
// and, if already filed, deleted from the library. With alone it stays, identified on its
// own; a file already filed is filed again from where it is.
func (l *Library) undo(cmd *cobra.Command, f store.GroupFile, alone bool) error {
	ctx := cmd.Context()
	if f.State != "in" {
		cmd.Printf("↩️ File %d (%s) already left the group.", f.N, f.Name)
		return nil
	}
	if alone {
		if err := l.store.SetGroupFile(ctx, f.GroupID, f.N, "alone", ""); err != nil {
			return err
		}
		if f.Placed != "" {
			if _, _, err := l.queue.Enqueue(ctx, Request{Path: f.Placed, Name: f.Name, Status: f.StatusID}, EnqueueAgain); err != nil {
				return err
			}
		}
		cmd.Printf("↩️ File %d (%s) left the group; it is identified on its own.", f.N, f.Name)
		return nil
	}
	if err := l.store.SetGroupFile(ctx, f.GroupID, f.N, "removed", ""); err != nil {
		return err
	}
	if f.JobID != 0 {
		_ = l.runner.Cancel(ctx, f.JobID) // a finished download can't be cancelled; its file job deletes the file
	}
	if f.Placed != "" {
		removeWithSidecars(f.Placed)
		l.jellyfin.Changed()
		cmd.Printf("↩️ File %d (%s) left the group and was deleted from the library.", f.N, f.Name)
		return nil
	}
	cmd.Printf("↩️ File %d (%s) left the group; its download is cancelled.", f.N, f.Name)
	return nil
}

func (l *Library) showGroup(cmd *cobra.Command) error {
	g, ok, err := l.store.LatestGroup(cmd.Context(), GroupIdle)
	if err != nil {
		return err
	}
	if !ok {
		cmd.Print("📎 No group yet. /group <show> opens one.")
		return nil
	}
	files, err := l.store.GroupFiles(cmd.Context(), g.ID)
	if err != nil {
		return err
	}
	state := "open"
	if g.Closed {
		state = "closed"
	}
	cmd.Printf("📎 %s (%s), %d files", titleLabel(g.Title), state, len(files))
	for _, f := range files {
		what := "on its way"
		switch {
		case f.State == "removed":
			what = "taken out"
		case f.State == "alone":
			what = "identified on its own"
		case f.Placed != "":
			what = "filed"
		}
		cmd.Printf("\n%d. %s · %s", f.N, f.Name, what)
	}
	return nil
}

var trailingYear = regexp.MustCompile(`\s*\(?((?:19|20)\d{2})\)?\s*$`)

// openGroup opens a group for a show given by link or name; when the name is unclear it
// asks you to pick, in a reply.
func (l *Library) openGroup(ctx context.Context, text string) error {
	msg := chat.MessageFrom(ctx)
	if ids, kind, ok := identify.ParseLink(text); ok {
		if l.titles == nil {
			return errors.New("a link needs TMDB_API_KEY; give the show's name instead")
		}
		t, err := l.titles.Lookup(ctx, cmpKind(kind), ids)
		if err != nil {
			return fmt.Errorf("could not look the link up: %w", err)
		}
		return l.startGroup(ctx, *t, msg.ID)
	}
	name, year := text, 0
	if m := trailingYear.FindStringSubmatchIndex(text); m != nil && m[0] > 0 {
		year, _ = strconv.Atoi(text[m[2]:m[3]])
		name = text[:m[0]]
	}
	if l.titles == nil {
		return l.startGroup(ctx, media.Title{Kind: media.KindSeries, Name: name, Year: year}, msg.ID)
	}
	found, err := identify.Find(ctx, l.titles, name, year, media.KindSeries)
	if err != nil {
		return err
	}
	if t, ok := identify.Pick(found); ok {
		return l.startGroup(ctx, t, msg.ID)
	}
	if len(found) == 0 {
		return fmt.Errorf("TMDB has no show called %q; send its TMDB link instead", name)
	}
	var choices []media.Title
	for _, c := range found[:min(len(found), 5)] {
		choices = append(choices, c.Title)
	}
	id, err := l.send.Send(ctx, chat.SavedMessages, fmt.Sprintf("📎 Which show is %q?%s\nReply with a number or its TMDB link.",
		name, choiceList(choices)), msg.ID)
	if err != nil {
		return err
	}
	payload, _ := json.Marshal(groupQuestion{Choices: choices})
	return l.store.Ask(ctx, chat.SavedMessages.ChannelID, id, store.Prompt{Kind: "group", Payload: string(payload)})
}

type groupQuestion struct {
	Choices []media.Title `json:"choices"`
}

func (l *Library) answerGroup(ctx context.Context, p store.Prompt, text string) error {
	var q groupQuestion
	if err := json.Unmarshal([]byte(p.Payload), &q); err != nil {
		return err
	}
	t, ok := choose(text, q.Choices)
	if !ok {
		_, _ = l.send.Send(ctx, chat.SavedMessages, "Reply with one of the numbers, or the show's TMDB link.", 0)
		return nil
	}
	if t.Name == "" { // a link: look it up
		if l.titles == nil {
			return errors.New("a link needs TMDB_API_KEY")
		}
		found, err := l.titles.Lookup(ctx, cmpKind(t.Kind), t.IDs)
		if err != nil {
			return err
		}
		t = *found
	}
	return l.startGroup(ctx, t, 0)
}

func (l *Library) startGroup(ctx context.Context, t media.Title, replyTo int) error {
	if t.Kind != media.KindSeries {
		return fmt.Errorf("%s is a movie; groups are for a show's episodes", titleLabel(t))
	}
	if _, err := l.store.OpenGroup(ctx, t); err != nil {
		return err
	}
	_, err := l.send.Send(ctx, chat.SavedMessages, fmt.Sprintf("📎 Group open: %s.\nVideos you send now are its episodes. "+
		"/group done closes it; it also closes after %d minutes without a file.", titleLabel(t), int(GroupIdle.Minutes())), replyTo)
	return err
}

// cmpKind is kind, or a show when a link did not say (an IMDb id).
func cmpKind(kind media.Kind) media.Kind {
	if kind == "" {
		return media.KindSeries
	}
	return kind
}

func (l *Library) aliasCommand() *cobra.Command {
	c := &cobra.Command{
		Use:   "alias",
		Short: "List the names TellyFin learned titles by",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			as, err := l.store.Aliases(cmd.Context(), 20)
			if err != nil {
				return err
			}
			if len(as) == 0 {
				cmd.Print("No names learned yet.")
				return nil
			}
			cmd.Print("🏷 Names learned, newest first:")
			for _, a := range as {
				from := "from TMDB"
				if a.Source == store.AliasUser {
					from = "from you"
				}
				cmd.Printf("\n• %s → %s (%s)", a.Name, titleLabel(a.Title), from)
			}
			return nil
		},
	}
	c.AddCommand(&cobra.Command{
		Use:   "remove <name>",
		Short: "Forget a learned name, so files by that name are identified afresh",
		Args:  cobra.MinimumNArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			name := identify.Normalize(strings.Join(args, " "))
			n, err := l.store.ForgetAlias(cmd.Context(), name)
			if err != nil {
				return err
			}
			if n == 0 {
				return fmt.Errorf("no learned name %q", name)
			}
			cmd.Printf("🏷 Forgot %q.", name)
			return nil
		},
	})
	return c
}
