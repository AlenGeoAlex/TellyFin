// Command tellyfin is the only place where adapters are built and wired together.
//
//	tellyfin                   run the bot (same as `tellyfin run`)
//	tellyfin login             log in with a new device session (interactive)
//	tellyfin peek              look at a channel's posts without indexing them
//	tellyfin version           print the version
package main

import (
	"context"
	"fmt"
	"log/slog"
	"os"
	"os/signal"
	"syscall"

	"github.com/spf13/cobra"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/config"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/logging"
)

// version is set at build time with -ldflags "-X main.version=...".
var version = "dev"

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	err := rootCommand().ExecuteContext(ctx)
	stop()
	if err != nil {
		fmt.Fprintln(os.Stderr, "tellyfin:", err)
		os.Exit(1)
	}
}

func rootCommand() *cobra.Command {
	var e env
	run := runCommand(&e)
	root := &cobra.Command{
		Use:               "tellyfin",
		Short:             "Find, download and file media from Telegram into Jellyfin",
		Version:           version,
		Args:              cobra.NoArgs,
		RunE:              run.RunE, // plain `tellyfin` runs the bot
		SilenceErrors:     true,     // main prints the error once
		CompletionOptions: cobra.CompletionOptions{DisableDefaultCmd: true},
		PersistentPreRunE: func(cmd *cobra.Command, _ []string) error {
			cmd.SilenceUsage = true // past argument checks, a failure is not a usage mistake
			if cmd.Name() == "version" {
				return nil
			}
			return e.load()
		},
	}
	root.AddCommand(run, loginCommand(&e), peekCommand(&e), &cobra.Command{
		Use:   "version",
		Short: "Print the version",
		Args:  cobra.NoArgs,
		Run:   func(*cobra.Command, []string) { fmt.Println(version) },
	})
	return root
}

// env is what every command needs: the config and a logger. It is loaded after argument
// checks, so `tellyfin --help` works without any configuration.
type env struct {
	cfg config.Config
	log *slog.Logger
}

func (e *env) load() error {
	cfg, err := config.Load()
	if err != nil {
		return fmt.Errorf("config:\n%w", err)
	}
	e.cfg = cfg
	e.log, _ = logging.New(os.Stderr, cfg.Log)
	if err := os.MkdirAll(cfg.DataDir, 0o700); err != nil {
		return fmt.Errorf("data dir: %w", err)
	}
	return nil
}
