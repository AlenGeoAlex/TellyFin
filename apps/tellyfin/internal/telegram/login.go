package telegram

import (
	"context"
	"errors"
	"fmt"

	"github.com/gotd/td/telegram/auth"
	"github.com/gotd/td/tg"
)

// Prompter asks you for what a login needs. `tellyfin login` reads them from the terminal.
type Prompter interface {
	Phone(ctx context.Context) (string, error)
	// Code asks for the login code; sentVia says where Telegram sent it.
	Code(ctx context.Context, sentVia string) (string, error)
	// Password asks for the two-step verification password, if the account has one.
	Password(ctx context.Context) (string, error)
}

// Login signs in with a new device session saved to the session file, and returns the
// account. It does nothing if the session is already logged in.
func (c *Client) Login(ctx context.Context, p Prompter) (*tg.User, error) {
	var user *tg.User
	err := c.waiter.Run(ctx, func(ctx context.Context) error {
		return c.tg.Run(ctx, func(ctx context.Context) error {
			status, err := c.tg.Auth().Status(ctx)
			if err != nil {
				return fmt.Errorf("check session: %w", err)
			}
			if !status.Authorized {
				flow := auth.NewFlow(prompter{p}, auth.SendCodeOptions{})
				if err := flow.Run(ctx, c.tg.Auth()); err != nil {
					return fmt.Errorf("login: %w", err)
				}
			}
			user, err = c.tg.Self(ctx)
			return err
		})
	})
	return user, err
}

// prompter adapts a Prompter to gotd's login flow. Signing up a new account is not supported.
type prompter struct{ p Prompter }

func (a prompter) Phone(ctx context.Context) (string, error)    { return a.p.Phone(ctx) }
func (a prompter) Password(ctx context.Context) (string, error) { return a.p.Password(ctx) }

func (a prompter) Code(ctx context.Context, sent *tg.AuthSentCode) (string, error) {
	return a.p.Code(ctx, sentVia(sent))
}

func (a prompter) AcceptTermsOfService(context.Context, tg.HelpTermsOfService) error {
	return errors.New("this phone number has no Telegram account; sign up in an official app first")
}

func (a prompter) SignUp(context.Context) (auth.UserInfo, error) {
	return auth.UserInfo{}, errors.New("signing up is not supported")
}

func sentVia(sent *tg.AuthSentCode) string {
	switch sent.Type.(type) {
	case *tg.AuthSentCodeTypeApp:
		return "your other Telegram apps"
	case *tg.AuthSentCodeTypeSMS:
		return "SMS"
	case *tg.AuthSentCodeTypeCall, *tg.AuthSentCodeTypeFlashCall, *tg.AuthSentCodeTypeMissedCall:
		return "a phone call"
	case *tg.AuthSentCodeTypeEmailCode:
		return "email"
	default:
		return "Telegram"
	}
}
