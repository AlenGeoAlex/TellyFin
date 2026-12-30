package library

import (
	"context"
	"fmt"
	"io"
	"log/slog"
	"net/http"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// Jellyfin asks Jellyfin to scan its libraries after files are filed, at most once per
// Every, so a season of episodes filed one after another is one scan.
type Jellyfin struct {
	url, key string
	http     *http.Client
	log      *slog.Logger
	kick     chan struct{}
	// Every is the least time between two scans.
	Every time.Duration
}

// NewJellyfin talks to Jellyfin at url with an API key (Dashboard → API Keys). Without
// both it does nothing.
func NewJellyfin(url, key string, log *slog.Logger) *Jellyfin {
	return &Jellyfin{url: strings.TrimRight(url, "/"), key: key, http: &http.Client{Timeout: 30 * time.Second},
		log: log.With("component", "jellyfin"), kick: make(chan struct{}, 1), Every: time.Minute}
}

func (j *Jellyfin) enabled() bool { return j != nil && j.url != "" && j.key != "" }

// Changed says the library changed; a scan follows within Every.
func (j *Jellyfin) Changed() {
	if !j.enabled() {
		return
	}
	select {
	case j.kick <- struct{}{}:
	default: // one is already due
	}
}

// Run sends the scans until ctx ends.
func (j *Jellyfin) Run(ctx context.Context) {
	if !j.enabled() {
		return
	}
	var last time.Time
	for {
		select {
		case <-ctx.Done():
			return
		case <-j.kick:
		}
		if wait := j.Every - time.Since(last); wait > 0 {
			select {
			case <-ctx.Done():
				return
			case <-time.After(wait):
			}
		}
		select { // a change during the wait is covered by this scan
		case <-j.kick:
		default:
		}
		last = time.Now()
		if err := j.refresh(ctx); err != nil {
			j.log.Warn("library scan request failed", "err", err)
		} else {
			j.log.Info("asked Jellyfin to scan its libraries")
		}
	}
}

// refresh starts a scan of every library (POST /Library/Refresh); Jellyfin answers at once
// and scans in the background.
func (j *Jellyfin) refresh(ctx context.Context) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, j.url+"/Library/Refresh", nil)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", fmt.Sprintf(`MediaBrowser Client="TellyFin", Token="%s"`, j.key))
	resp, err := j.http.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode/100 != 2 {
		body, _ := io.ReadAll(io.LimitReader(resp.Body, 512))
		return fmt.Errorf("%s: %s", resp.Status, strings.TrimSpace(string(body)))
	}
	return nil
}

// Inside reports whether dir is root or a folder under it.
func Inside(root, dir string) bool {
	rel, err := filepath.Rel(filepath.Clean(root), filepath.Clean(dir))
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

// HideFromJellyfin creates dir with a .ignore file in it: Jellyfin skips a folder that has one.
func HideFromJellyfin(dir string) error {
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	f, err := os.OpenFile(filepath.Join(dir, ".ignore"), os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return err
	}
	return f.Close()
}
