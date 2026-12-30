package telegram

import (
	"context"
	"errors"
	"fmt"

	"github.com/gotd/td/telegram/updates"
	"github.com/gotd/td/tg"
)

// ErrNotLoggedIn means the session file is missing or no longer valid.
var ErrNotLoggedIn = errors.New("telegram: not logged in, run `tellyfin login`")

// Run connects, checks the session is logged in, and calls f with the API until ctx ends
// or f returns. With Handlers, updates are received while f runs. It never logs in by
// itself: that needs you, so it is `tellyfin login`.
func (c *Client) Run(ctx context.Context, f func(ctx context.Context, api *tg.Client) error) error {
	return c.waiter.Run(ctx, func(ctx context.Context) error {
		return c.tg.Run(ctx, func(ctx context.Context) error {
			status, err := c.tg.Auth().Status(ctx)
			if err != nil {
				return fmt.Errorf("telegram: check session: %w", err)
			}
			if !status.Authorized {
				return ErrNotLoggedIn
			}
			c.self = status.User.ID
			c.log.Info("connected", "user", displayName(status.User), "id", status.User.ID)
			if c.updates == nil {
				return f(ctx, c.tg.API())
			}
			return c.withUpdates(ctx, status.User.ID, f)
		})
	})
}

// withUpdates runs gotd's updates manager beside f; whichever ends first stops the other.
func (c *Client) withUpdates(ctx context.Context, self int64, f func(ctx context.Context, api *tg.Client) error) error {
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()

	done := make(chan error, 1)
	go func() {
		err := c.updates.Run(ctx, c.tg.API(), self, updates.AuthOptions{})
		cancel()
		done <- err
	}()
	fErr := f(ctx, c.tg.API())
	cancel()
	uErr := <-done
	if fErr != nil {
		return fErr
	}
	if uErr != nil && !errors.Is(uErr, context.Canceled) {
		return fmt.Errorf("telegram: updates: %w", uErr)
	}
	return nil
}

func displayName(u *tg.User) string {
	if u.Username != "" {
		return "@" + u.Username
	}
	return u.FirstName
}
