// Package config loads and validates TellyFin's configuration from the environment.
//
// Each adapter adds its own section when it is built, so this file only grows one
// struct and a few lines in load per adapter. Names that the TypeScript bot already
// used (API_ID, API_HASH) are kept so the compose file carries over unchanged.
package config

import (
	"errors"
	"fmt"
	"log/slog"
	"os"
	"path/filepath"
	"strconv"
	"strings"
)

type Config struct {
	// DataDir holds the SQLite database and the Telegram session. Mount it as a volume.
	DataDir  string
	Telegram Telegram
	HTTP     HTTP
	Log      Log
	Download Download
	Hosts    Hosts
	JD       JDownloader
	Library  Library
	// Python runs the name parser; it must have guessit installed (the Docker image does).
	Python string
}

type Telegram struct {
	// APIID and APIHash come from my.telegram.org.
	APIID   int
	APIHash string
}

type Download struct {
	// Dir is where downloads land until the library step files them. Put it on the same
	// disk as the media library, so filing is a move and not a copy.
	Dir string
	// Concurrency is how many downloads run at once.
	Concurrency int
	// HostPriority orders a release's locations: hosts earlier in the list are tried first,
	// unlisted ones last. "telegram" stands for Telegram messages.
	HostPriority []string
}

// Hosts holds the file hosts' credentials. Each is optional: without one, a host is used
// the way a visitor without an account would use it, where that works.
type Hosts struct {
	PixeldrainAPIKey string
	FileKeeperAPIKey string
}

// JDownloader opens DLC containers and downloads from hosts TellyFin has no code for.
// Without a URL both are turned off.
type JDownloader struct {
	URL string // its local API, e.g. http://jdownloader:3128
	// Shared is a folder both containers mount: DLC files go in, JDownloader's downloads
	// come out. SharedInJD is the same folder's path inside JDownloader's container.
	Shared, SharedInJD string
}

// Library is where the file job puts videos, named the way Jellyfin expects, and the
// services it asks: TMDB for titles, Jellyfin to scan.
type Library struct {
	// Root is the folder Jellyfin reads. Put DOWNLOAD_DIR on the same disk, so filing is a move.
	Root string
	// MoviePath and SeriesPath are paths under Root with placeholders, e.g.
	// movies/{LANGUAGE_NAME}/{TITLE} ({YEAR})/{TITLE} {YEAR}.{EXT}
	MoviePath, SeriesPath string
	// TMDBAPIKey (v3) finds the real title; without it the parsed name is used as it is.
	TMDBAPIKey string
	// LanguagesPath is a language.json naming {LANGUAGE_NAME} folders ("ml": "malayalam");
	// without it languages get their English names.
	LanguagesPath string
	// JellyfinURL and JellyfinAPIKey let TellyFin ask Jellyfin to scan; without them it doesn't.
	JellyfinURL, JellyfinAPIKey string
}

type HTTP struct {
	// Addr serves the index page and /healthz; "" turns them off.
	Addr string
}

type LogFormat string

const (
	LogText LogFormat = "text"
	LogJSON LogFormat = "json"
)

type Log struct {
	Level  slog.Level
	Format LogFormat
}

func (c Config) DatabasePath() string { return filepath.Join(c.DataDir, "tellyfin.db") }
func (c Config) SessionPath() string  { return filepath.Join(c.DataDir, "session.json") }
func (c Config) UpdatesPath() string  { return filepath.Join(c.DataDir, "updates.json") }

// LogValue lets the whole config be logged at startup with the secrets masked.
func (c Config) LogValue() slog.Value {
	return slog.GroupValue(
		slog.String("data_dir", c.DataDir),
		slog.Int("api_id", c.Telegram.APIID),
		slog.String("api_hash", mask(c.Telegram.APIHash)),
		slog.String("http_addr", c.HTTP.Addr),
		slog.String("python", c.Python),
		slog.String("download_dir", c.Download.Dir),
		slog.Int("download_concurrency", c.Download.Concurrency),
		slog.String("host_priority", strings.Join(c.Download.HostPriority, ",")),
		slog.String("pixeldrain_api_key", mask(c.Hosts.PixeldrainAPIKey)),
		slog.String("filekeeper_api_key", mask(c.Hosts.FileKeeperAPIKey)),
		slog.String("jdownloader_url", c.JD.URL),
		slog.String("jdownloader_shared", c.JD.Shared),
		slog.String("media_root", c.Library.Root),
		slog.String("movie_path", c.Library.MoviePath),
		slog.String("series_path", c.Library.SeriesPath),
		slog.String("tmdb_api_key", mask(c.Library.TMDBAPIKey)),
		slog.String("language_json_path", c.Library.LanguagesPath),
		slog.String("jellyfin_url", c.Library.JellyfinURL),
		slog.String("jellyfin_api_key", mask(c.Library.JellyfinAPIKey)),
		slog.String("log_level", c.Log.Level.String()),
		slog.String("log_format", string(c.Log.Format)),
	)
}

// Load reads the process environment and reports every problem at once.
func Load() (Config, error) { return load(os.Getenv) }

func load(getenv func(string) string) (Config, error) {
	env := func(key, fallback string) string {
		if v := strings.TrimSpace(getenv(key)); v != "" {
			return v
		}
		return fallback
	}
	var errs []error

	cfg := Config{
		DataDir:  env("DATA_DIR", "./data"),
		Telegram: Telegram{APIHash: env("API_HASH", "")},
		HTTP:     HTTP{Addr: env("HTTP_ADDR", ":8080")},
		Log:      Log{Format: LogFormat(strings.ToLower(env("LOG_FORMAT", string(LogText))))},
		Python:   env("PARSER_PYTHON", "python3"),
	}

	if raw := env("API_ID", ""); raw == "" {
		errs = append(errs, errors.New("API_ID is required"))
	} else if id, err := strconv.Atoi(raw); err != nil || id <= 0 {
		errs = append(errs, fmt.Errorf("API_ID must be a positive integer, got %q", raw))
	} else {
		cfg.Telegram.APIID = id
	}
	if cfg.Telegram.APIHash == "" {
		errs = append(errs, errors.New("API_HASH is required"))
	}

	cfg.Download.Dir = env("DOWNLOAD_DIR", filepath.Join(cfg.DataDir, "downloads"))
	if n, err := strconv.Atoi(env("DOWNLOAD_CONCURRENCY", "2")); err != nil || n < 1 || n > 8 {
		errs = append(errs, fmt.Errorf("DOWNLOAD_CONCURRENCY must be 1 to 8, got %q", getenv("DOWNLOAD_CONCURRENCY")))
	} else {
		cfg.Download.Concurrency = n
	}

	for _, h := range strings.Split(env("HOST_PRIORITY", "telegram,pixeldrain.com,filekeeper.net"), ",") {
		if h = strings.ToLower(strings.TrimSpace(h)); h != "" {
			cfg.Download.HostPriority = append(cfg.Download.HostPriority, h)
		}
	}
	cfg.Hosts = Hosts{ // names kept from the TypeScript bot
		PixeldrainAPIKey: env("PIXEL_DRAIN_API_KEY", ""),
		FileKeeperAPIKey: env("FILEKEEPER_API_KEY", ""),
	}

	cfg.JD.URL = env("JDOWNLOADER_URL", "")
	cfg.JD.Shared = env("JDOWNLOADER_DLC_PATH", filepath.Join(cfg.DataDir, "jdownloader")) // name kept from the TypeScript bot
	cfg.JD.SharedInJD = env("JDOWNLOADER_DLC_CONTAINER_PATH", cfg.JD.Shared)

	cfg.Library = Library{ // names and templates kept from the TypeScript bot
		Root:           env("MEDIA_ROOT", filepath.Join(cfg.DataDir, "media")),
		MoviePath:      env("MOVIE_PATH", "movies/{LANGUAGE_NAME}/{TITLE} ({YEAR})/{TITLE} {YEAR}.{EXT}"),
		SeriesPath:     env("SERIES_PATH", "shows/{LANGUAGE_NAME}/{TITLE} ({YEAR})/Season {SEASON_PAD}/{TITLE} {SEASON_EPISODE}.{EXT}"),
		TMDBAPIKey:     env("TMDB_API_KEY", ""),
		LanguagesPath:  env("LANGUAGE_JSON_PATH", ""),
		JellyfinURL:    env("JELLYFIN_URL", ""),
		JellyfinAPIKey: env("JELLYFIN_API_KEY", ""),
	}

	if err := cfg.Log.Level.UnmarshalText([]byte(env("LOG_LEVEL", "info"))); err != nil {
		errs = append(errs, fmt.Errorf("LOG_LEVEL: %w", err))
	}
	if cfg.Log.Format != LogText && cfg.Log.Format != LogJSON {
		errs = append(errs, fmt.Errorf("LOG_FORMAT must be %q or %q, got %q", LogText, LogJSON, cfg.Log.Format))
	}

	return cfg, errors.Join(errs...)
}

func mask(secret string) string {
	if secret == "" {
		return ""
	}
	return "***"
}
