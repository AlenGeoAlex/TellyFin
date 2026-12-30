// Package telegram is TellyFin's only Telegram client: one userbot session on your own account.
//
// Every API call goes through two middlewares, slow side first, because this is a personal
// account (see "Telegram account safety" in ARCHITECTURE.md):
//
//   - a rate limiter, so requests leave at a steady pace and most flood waits never happen.
//     File parts are exempt: a download is hundreds of part requests, which official apps
//     send in parallel too, and pacing them would cap downloads at about 0.5 MB/s;
//   - gotd's flood-wait waiter, which waits out FLOOD_WAIT_X instead of retrying early, and
//     gives up with an error when Telegram asks for a wait longer than MaxFloodWait.
package telegram

import (
	"context"
	"fmt"
	"log/slog"
	"runtime"
	"sync/atomic"
	"time"

	"github.com/gotd/contrib/middleware/floodwait"
	"github.com/gotd/contrib/middleware/ratelimit"
	"github.com/gotd/log/logslog"
	"github.com/gotd/td/bin"
	"github.com/gotd/td/session"
	"github.com/gotd/td/telegram"
	"github.com/gotd/td/telegram/updates"
	"github.com/gotd/td/tg"
	"golang.org/x/time/rate"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/config"
)

const (
	// RequestsPerSecond and Burst pace every API call of the account.
	RequestsPerSecond = 1
	Burst             = 3
	// MaxFloodWait is the longest flood wait the waiter sits out. A longer one fails the
	// call, so a job can end its attempt with jobs.RetryAfter instead of holding a worker.
	MaxFloodWait = time.Minute
)

// Client wraps gotd's client with TellyFin's session file, pacing and logging.
type Client struct {
	tg      *telegram.Client
	waiter  *floodwait.Waiter
	log     *slog.Logger
	updates *updates.Manager // nil unless built with Handlers
	on      *Handlers
	self    int64   // your user id, set once connected
	sent    sentIDs // messages TellyFin sent, so they are never read back as commands
	ready   atomic.Bool
}

// Connected reports whether the connection to Telegram is up.
func (c *Client) Connected() bool { return c.ready.Load() }

// New builds a client; nothing connects until Run or Login. With on set, the client
// receives updates (new channel posts, your own messages) and hands them to on.
func New(cfg config.Config, version string, log *slog.Logger, on *Handlers) *Client {
	log = log.With("component", "telegram")
	waiter := floodwait.NewWaiter().
		WithMaxWait(MaxFloodWait).
		WithCallback(func(_ context.Context, w floodwait.FloodWait) {
			log.Warn("flood wait", "request", w.Name, "wait", w.Duration)
		})

	c := &Client{waiter: waiter, log: log, on: on}
	var handler telegram.UpdateHandler
	if on != nil {
		c.updates = c.newUpdates(cfg.UpdatesPath())
		handler = c.updates
	}
	c.tg = telegram.NewClient(cfg.Telegram.APIID, cfg.Telegram.APIHash, telegram.Options{
		SessionStorage: &session.FileStorage{Path: cfg.SessionPath()},
		UpdateHandler:  handler,
		NoUpdates:      on == nil,
		Logger:         logslog.New(log.With("source", "gotd")),
		Middlewares: []telegram.Middleware{
			pace(rate.Limit(RequestsPerSecond), Burst),
			waiter,
		},
		Device: telegram.DeviceConfig{
			DeviceModel:   "TellyFin",
			SystemVersion: runtime.GOOS,
			AppVersion:    version,
		},
		OnAuthLost:        c.onAuthLost,
		OnFrozen:          c.onFrozen,
		OnConnectionState: c.onConnectionState,
	})
	return c
}

// pace rate-limits every request except file parts (see the package comment).
// The flood-wait waiter still covers file parts.
func pace(limit rate.Limit, burst int) telegram.Middleware {
	limited := ratelimit.New(limit, burst)
	return telegram.MiddlewareFunc(func(next tg.Invoker) telegram.InvokeFunc {
		slow := limited.Handle(next)
		return func(ctx context.Context, input bin.Encoder, output bin.Decoder) error {
			switch input.(type) {
			case *tg.UploadGetFileRequest, *tg.UploadGetFileHashesRequest,
				*tg.UploadGetCDNFileRequest, *tg.UploadGetCDNFileHashesRequest:
				return next.Invoke(ctx, input, output)
			}
			return slow.Invoke(ctx, input, output)
		}
	})
}

// onAuthLost stops the client: the session was ended (for example from Settings → Devices)
// and only you can log in again, so retrying would only hammer Telegram.
func (c *Client) onAuthLost(_ context.Context, err error) error {
	c.log.Error("session ended by Telegram, run `tellyfin login` again", "err", err)
	return fmt.Errorf("%w: %v", ErrNotLoggedIn, err)
}

// onFrozen reports a frozen account; it stays signed in and can read, but most actions fail.
func (c *Client) onFrozen(_ context.Context, state telegram.FreezeState) {
	c.log.Error("account is frozen by Telegram", "until", state.Until, "appeal", state.AppealURL)
}

func (c *Client) onConnectionState(state telegram.ConnectionState) {
	c.log.Debug("connection state", "state", state.String())
	c.ready.Store(state == telegram.ConnectionStateReady)
}
