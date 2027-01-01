package download

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/spf13/cobra"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/chat"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/jobs"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/library"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/store"
)

// Commands returns the chat commands of downloads.
func (d *Downloads) Commands() []chat.Command {
	return []chat.Command{d.getCommand, d.statusCommand, d.cancelCommand, d.dropCommand}
}

func (d *Downloads) getCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "get <#id>... [hints]",
		Short: "Download files found with /search",
		Long: "Download files found with /search. Hints after the numbers apply to all of them:\n" +
			"pwd 671 for an archive's password, e3 or s01e2-5 to take only those episodes from a pack.",
		Example:            "/get #137\n/get 130 131 132\n/get #140 pwd 671 e3",
		Args:               cobra.MinimumNArgs(1),
		DisableFlagParsing: true,
		RunE: func(cmd *cobra.Command, args []string) error {
			var errs []error
			var ids []int64
			var rest []string
			for _, arg := range args {
				id, err := strconv.ParseInt(strings.TrimPrefix(arg, "#"), 10, 64)
				switch {
				case err == nil && id > 0:
					ids = append(ids, id)
				case strings.HasPrefix(arg, "#"):
					errs = append(errs, fmt.Errorf("%q is not a file number like #137", arg))
				default:
					rest = append(rest, arg)
				}
			}
			hints := ParseHints(strings.Join(rest, " "))
			if len(rest) > 0 && hints.Password == "" && len(hints.Episodes) == 0 && hints.IDs == (media.IDs{}) {
				errs = append(errs, fmt.Errorf("%q is neither a file number like #137 nor a hint", strings.Join(rest, " ")))
				ids = nil
			}
			for _, id := range ids {
				if err := d.get(cmd.Context(), id, hints); err != nil {
					errs = append(errs, err)
				}
			}
			return errors.Join(errs...)
		},
	}
}

// Get queues an indexed file for download, as /get does, with its status message in
// Saved Messages. The index page's download buttons use it.
func (d *Downloads) Get(ctx context.Context, releaseID int64) error {
	return d.get(ctx, releaseID, Hints{})
}

// get queues one release. Its status message is the reply; nothing else is said.
func (d *Downloads) get(ctx context.Context, id int64, hints Hints) error {
	r, err := d.store.ReleaseFile(ctx, id)
	if err != nil {
		return err
	}
	if len(r.Locations) == 0 {
		return fmt.Errorf("#%d: none of the posts with this file are left", id)
	}
	// Keyed by document like drop-ins, so /get and a drop of the same file share one job.
	dedupe := fmt.Sprintf("release:%d", id)
	if uid := r.Locations[0].FileUniqueID; uid != "" {
		dedupe = "document:" + uid
	}
	// The post's caption often carries the password; hints typed with /get win over it.
	return d.enqueue(ctx, Request{ReleaseID: id, Name: r.FileName, Size: r.Size, Locations: r.Locations,
		Hints: hints.Merge(ParseHints(r.Caption)), Caption: r.Caption},
		chat.MessageFrom(ctx).ID, dedupe)
}

// enqueue posts the status message as a reply, then queues the job that edits it.
func (d *Downloads) enqueue(ctx context.Context, req Request, replyTo int, dedupe string) error {
	statusID, err := d.send.Send(ctx, req.StatusChat, fmt.Sprintf("⏳ %s (%s)\nqueued", req.Name, Size(req.Size)), replyTo)
	if err != nil {
		d.log.Warn("status message failed; downloading without one", "err", err)
	}
	req.Status = statusID
	receipt := d.tag(ctx, &req, replyTo)
	id, created, err := d.queue.Enqueue(ctx, req, jobs.EnqueueOptions{DedupeKey: dedupe})
	if err != nil {
		return err
	}
	text := fmt.Sprintf("⏳ %s (%s)\nqueued · job %d · /cancel %d", req.Name, Size(req.Size), id, id)
	if h := req.Hints.String(); h != "" {
		text += "\n" + h
	}
	switch {
	case !created:
		text = fmt.Sprintf("⏳ %s\nalready queued as job %d", req.Name, id)
		if receipt != "" { // the queued job has its own place, or none
			_ = d.groups.Untag(ctx, req.Group)
		}
	case receipt != "":
		text += "\n" + receipt
		if err := d.groups.Queued(ctx, req.Group, id, statusID); err != nil {
			d.log.Warn("group file not updated", "err", err)
		}
	}
	if statusID != 0 {
		_ = d.send.Edit(ctx, req.StatusChat, statusID, text)
	}
	return nil
}

// tag puts a video you sent to Saved Messages into the open group, if there is one, and
// returns the receipt line for its status message.
func (d *Downloads) tag(ctx context.Context, req *Request, messageID int) string {
	if d.groups == nil || req.StatusChat != chat.SavedMessages || !library.IsVideo(req.Name) {
		return ""
	}
	ref, receipt, ok, err := d.groups.Tag(ctx, messageID, req.Name)
	if err != nil {
		d.log.Warn("could not add the file to the group", "err", err)
	}
	if !ok {
		return ""
	}
	req.Group = ref
	return receipt
}

func (d *Downloads) statusCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "status",
		Short: "Show running and queued downloads",
		Args:  cobra.NoArgs,
		RunE: func(cmd *cobra.Command, _ []string) error {
			waiting, err := d.queue.Waiting(cmd.Context(), 20)
			if err != nil {
				return err
			}
			cmd.Print(statusText(d.runner.Running(), waiting, time.Now()))
			return nil
		},
	}
}

func statusText(running []jobs.Status, waiting []jobs.Waiting[Request], now time.Time) string {
	var b strings.Builder
	b.WriteString("📊 Downloads")
	n := 0
	for _, s := range running {
		icon := map[string]string{"download": "⬇️", "dlc": "🔓", "extract": "📂", "file": "📚"}[s.Kind]
		if icon == "" {
			continue
		}
		n++
		fmt.Fprintf(&b, "\n%s %s\n    job %d · attempt %d", icon, s.Message, s.ID, s.Attempt)
	}
	for _, w := range waiting {
		n++
		when := "queued"
		if w.Retry {
			when = "retrying"
			if w.At.After(now) {
				when += " in " + Duration(w.At.Sub(now))
			}
		}
		fmt.Fprintf(&b, "\n⏳ %s (%s)\n    job %d · %s", w.Payload.Name, Size(w.Payload.Size), w.ID, when)
	}
	if n == 0 {
		return "📊 No downloads running or queued."
	}
	return b.String()
}

func (d *Downloads) cancelCommand() *cobra.Command {
	return &cobra.Command{
		Use:   "cancel <job>",
		Short: "Stop a download (its job number is in its status message)",
		Args:  cobra.ExactArgs(1),
		RunE: func(cmd *cobra.Command, args []string) error {
			id, err := strconv.ParseInt(args[0], 10, 64)
			if err != nil {
				return fmt.Errorf("%q is not a job number", args[0])
			}
			if err := d.runner.Cancel(cmd.Context(), id); err != nil {
				if errors.Is(err, store.ErrNotFound) || errors.Is(err, jobs.ErrNotFound) {
					return fmt.Errorf("no running or queued job %d", id)
				}
				return err
			}
			cmd.Printf("⏹ Job %d cancelled.", id)
			return nil
		},
	}
}
