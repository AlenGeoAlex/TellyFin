package main

import (
	"bufio"
	"context"
	"fmt"
	"log/slog"
	"os"
	"strings"

	"github.com/spf13/cobra"
	"golang.org/x/term"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/config"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/telegram"
)

func loginCommand(e *env) *cobra.Command {
	return &cobra.Command{
		Use:   "login",
		Short: "Log in to Telegram with a new device session (interactive)",
		Args:  cobra.NoArgs,
		RunE:  func(cmd *cobra.Command, _ []string) error { return login(cmd.Context(), e.cfg, e.log) },
	}
}

// login creates a new device session in the session file. In Docker:
//
//	docker compose run --rm -it tellyfin login
func login(ctx context.Context, cfg config.Config, log *slog.Logger) error {
	tgc := telegram.New(cfg, version, log, nil)
	user, err := tgc.Login(ctx, terminal{in: bufio.NewReader(os.Stdin)})
	if err != nil {
		return err
	}
	fmt.Printf("Logged in as %s %s (id %d). Session saved to %s\n", user.FirstName, user.LastName, user.ID, cfg.SessionPath())
	return nil
}

// terminal asks for login details on stdin; the password is not echoed.
type terminal struct{ in *bufio.Reader }

func (t terminal) Phone(context.Context) (string, error) {
	return t.ask("Phone number (international format, e.g. +91...): ")
}

func (t terminal) Code(_ context.Context, sentVia string) (string, error) {
	return t.ask("Login code sent via " + sentVia + ": ")
}

func (t terminal) Password(context.Context) (string, error) {
	fmt.Print("Two-step verification password: ")
	if !term.IsTerminal(int(os.Stdin.Fd())) {
		return t.ask("")
	}
	b, err := term.ReadPassword(int(os.Stdin.Fd()))
	fmt.Println()
	return string(b), err
}

func (t terminal) ask(prompt string) (string, error) {
	fmt.Print(prompt)
	line, err := t.in.ReadString('\n')
	if err != nil && line == "" {
		return "", err
	}
	return strings.TrimSpace(line), nil
}
