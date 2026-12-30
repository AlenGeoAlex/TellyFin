// Package logging builds the process logger. Everything logs through log/slog;
// libraries with their own logger interface (gotd, later) get an adapter here.
//
// Packages receive a *slog.Logger and add their own context with With, for example
// logger.With("component", "fetch", "fetcher", f.Name()), so one log line can be
// traced back to the adapter that wrote it.
package logging

import (
	"io"
	"log/slog"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/config"
)

// New returns the root logger and its level. The level can be changed while the
// process runs, so a chat command can turn on debug logging without a restart.
func New(w io.Writer, cfg config.Log) (*slog.Logger, *slog.LevelVar) {
	level := new(slog.LevelVar)
	level.Set(cfg.Level)

	opts := &slog.HandlerOptions{Level: level}
	var h slog.Handler
	if cfg.Format == config.LogJSON {
		h = slog.NewJSONHandler(w, opts)
	} else {
		h = slog.NewTextHandler(w, opts)
	}
	return slog.New(h), level
}
