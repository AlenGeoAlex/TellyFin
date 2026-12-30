package index

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"time"

	"github.com/gotd/td/tgerr"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/jobs"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/store"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/telegram"
)

// channelJob is the payload of both index jobs.
type channelJob struct {
	ChannelID int64 `json:"channel_id"`
}

// Register adds the backfill and catch-up jobs to the runner.
func (ix *Indexer) Register(r *jobs.Runner) {
	ix.backfill = jobs.Register[channelJob](r, backfillJob{ix})
	ix.catchUp = jobs.Register[channelJob](r, catchUpJob{ix})
}

// Resume queues what should run at startup: unfinished backfills, and a catch-up of every
// indexed channel for posts made while TellyFin was stopped.
func (ix *Indexer) Resume(ctx context.Context) error {
	list, err := ix.store.IndexedChannels(ctx)
	if err != nil {
		return err
	}
	for _, ch := range list {
		if !ch.BackfillDone {
			if err := ix.queueBackfill(ctx, ch.ID); err != nil {
				return err
			}
		}
		if ch.LastMessageID > 0 {
			if err := ix.queueCatchUp(ctx, ch.ID); err != nil {
				return err
			}
		}
	}
	return nil
}

// OnGap queues a catch-up for a channel whose live updates were lost.
func (ix *Indexer) OnGap(channelID int64) {
	if err := ix.queueCatchUp(context.Background(), channelID); err != nil {
		ix.log.Error("queue catch-up", "channel", channelID, "err", err)
	}
}

func (ix *Indexer) queueBackfill(ctx context.Context, id int64) error {
	_, _, err := ix.backfill.Enqueue(ctx, channelJob{id}, jobs.EnqueueOptions{
		Priority: -1, DedupeKey: "backfill:" + strconv.FormatInt(id, 10)})
	return err
}

func (ix *Indexer) queueCatchUp(ctx context.Context, id int64) error {
	_, _, err := ix.catchUp.Enqueue(ctx, channelJob{id}, jobs.EnqueueOptions{
		DedupeKey: "catchup:" + strconv.FormatInt(id, 10)})
	return err
}

// telegramError turns a long flood wait into "retry after", so the job gives its worker
// back instead of sleeping in it, and a channel you can no longer read into a final failure.
func telegramError(err error) error {
	if d, ok := tgerr.AsFloodWait(err); ok {
		return jobs.RetryAfter(err, d)
	}
	if tgerr.Is(err, "CHANNEL_PRIVATE", "CHANNEL_INVALID", "CHAT_FORBIDDEN") {
		return jobs.Permanent(err)
	}
	return err
}

func tgChannel(c store.Channel) telegram.Channel {
	return telegram.Channel{ID: c.ID, AccessHash: c.AccessHash, Title: c.Title, Username: c.Username}
}

// backfillJob reads an opted-in channel's history once, newest to oldest, one page every
// telegram.PagePause. Its place is saved after every page, so it resumes after a restart.
// Only one runs at a time, so backfills never add up to more than one reader.
type backfillJob struct{ ix *Indexer }

func (backfillJob) Spec() jobs.Spec {
	return jobs.Spec{Kind: "index_backfill", Concurrency: 1, MaxAttempts: 20, StallTimeout: 10 * time.Minute}
}

func (j backfillJob) Handle(ctx context.Context, job jobs.Job, p channelJob) error {
	ix := j.ix
	api, err := ix.client()
	if err != nil {
		return err
	}
	for {
		ch, err := ix.store.GetChannel(ctx, p.ChannelID)
		if errors.Is(err, store.ErrNotFound) {
			return jobs.Permanent(err)
		} else if err != nil {
			return err
		}
		if !ch.Indexed || ch.BackfillDone {
			return nil // opted out meanwhile, or finished
		}

		page, err := telegram.ReadPage(ctx, api, tgChannel(ch), ch.BackfillCursor, 0)
		if err != nil {
			return telegramError(err)
		}
		for _, post := range page.Posts {
			if err := ix.Save(ctx, post); err != nil {
				return err
			}
		}
		if ch.BackfillCursor == 0 && page.Highest > 0 { // first page: live indexing continues from here
			if err := ix.store.SeenMessage(ctx, ch.ID, page.Highest); err != nil {
				return err
			}
		}
		done := page.End || page.Lowest == 0
		if err := ix.store.SetBackfillCursor(ctx, ch.ID, page.Lowest, done); err != nil {
			return err
		}
		job.Progress(fmt.Sprintf("%s: history read down to message %d", ch.Title, page.Lowest))
		if done {
			ix.log.Info("backfill finished", "channel", ch.Title)
			return nil
		}
		if err := telegram.Sleep(ctx, telegram.PagePause); err != nil {
			return err
		}
	}
}

// catchUpJob reads what a channel posted after its newest indexed message.
type catchUpJob struct{ ix *Indexer }

func (catchUpJob) Spec() jobs.Spec {
	return jobs.Spec{Kind: "index_catchup", Concurrency: 1, MaxAttempts: 10, StallTimeout: 10 * time.Minute}
}

func (j catchUpJob) Handle(ctx context.Context, job jobs.Job, p channelJob) error {
	ix := j.ix
	api, err := ix.client()
	if err != nil {
		return err
	}
	ch, err := ix.store.GetChannel(ctx, p.ChannelID)
	if errors.Is(err, store.ErrNotFound) {
		return jobs.Permanent(err)
	} else if err != nil || !ch.Indexed || ch.LastMessageID == 0 {
		return err // a channel with nothing indexed yet is the backfill's to read
	}

	offset, highest, saved := 0, ch.LastMessageID, 0
	for {
		page, err := telegram.ReadPage(ctx, api, tgChannel(ch), offset, ch.LastMessageID)
		if err != nil {
			return telegramError(err)
		}
		for _, post := range page.Posts {
			if err := ix.Save(ctx, post); err != nil {
				return err
			}
			saved++
		}
		highest = max(highest, page.Highest)
		job.Progress(fmt.Sprintf("%s: caught up %d new files", ch.Title, saved))
		if page.End || page.Lowest == 0 {
			break
		}
		offset = page.Lowest
		if err := telegram.Sleep(ctx, telegram.PagePause); err != nil {
			return err
		}
	}
	return ix.store.SeenMessage(ctx, ch.ID, highest)
}
