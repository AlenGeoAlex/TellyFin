package jdownloader

import (
	"context"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"strings"
	"syscall"
	"time"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/fetch"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
)

// captchaLimit is how long a link may wait on a captcha before TellyFin gives up on it;
// nobody solves captchas here. A download that stops moving is ended by the job's stall timer.
const captchaLimit = 2 * time.Minute

// Fetcher is the last-resort host: it hands a host link no native host handles (gofile,
// send.now, ...) to JDownloader, waits for the download, and moves the file out of
// JDownloader's output folder. It is used only where no native host can.
//
// JDownloader keeps its own partial files, but TellyFin removes the links and the folder
// after every attempt, so a retry starts over.
type Fetcher struct {
	jd     *Client
	output Folder // where JDownloader writes; TellyFin moves the file out
}

func NewFetcher(jd *Client, output Folder) *Fetcher { return &Fetcher{jd: jd, output: output} }

func (f *Fetcher) Name() string { return "jdownloader" }

// Fallback marks it as the last resort: native hosts go first.
func (f *Fetcher) Fallback() {}

func (f *Fetcher) CanFetch(loc media.Location) bool {
	return loc.Type == media.LocationHost && loc.URL != ""
}

func (f *Fetcher) Fetch(ctx context.Context, loc media.Location, dest string, progress fetch.ProgressFunc) (fetch.Result, error) {
	token := fmt.Sprintf("tellyfin-%d", time.Now().UnixNano())
	local := filepath.Join(f.output.Local, ".incoming", token)
	defer os.RemoveAll(local)

	heartbeat := func() { progress(fetch.Progress{}) } // resolving is not a stall
	grabbed, err := f.jd.Grab(ctx, loc.URL, token, path.Join(f.output.Container, ".incoming", token), heartbeat)
	if err != nil {
		return fetch.Result{}, err
	}
	var linkIDs []int64
	defer func() { f.cleanUp(linkIDs, grabbed) }()
	online := slices.DeleteFunc(slices.Clone(grabbed), func(l GrabbedLink) bool { return l.Availability == "OFFLINE" })
	if len(online) == 0 {
		return fetch.Result{}, fmt.Errorf("%w: jdownloader reports %s offline", fetch.ErrGone, loc.URL)
	}
	linkIDs = ids(online)
	if err := f.jd.MoveToDownloads(ctx, linkIDs); err != nil {
		return fetch.Result{}, err
	}
	if err := f.jd.StartDownloads(ctx); err != nil {
		return fetch.Result{}, err
	}
	if err := f.wait(ctx, linkIDs, progress); err != nil {
		return fetch.Result{}, err
	}

	file, err := largestFile(local)
	if err != nil {
		return fetch.Result{}, err
	}
	if err := move(file, dest); err != nil {
		return fetch.Result{}, err
	}
	return fetch.Result{Name: filepath.Base(file)}, nil
}

var captchaStatus = regexp.MustCompile(`(?i)captcha`)

// wait polls the download list until every link is finished.
func (f *Fetcher) wait(ctx context.Context, linkIDs []int64, progress fetch.ProgressFunc) error {
	var captchaSince time.Time
	for {
		if err := sleep(ctx, pollEvery); err != nil {
			return err
		}
		all, err := f.jd.DownloadLinks(ctx)
		if err != nil {
			return err
		}
		links := slices.DeleteFunc(all, func(l DownloadLink) bool { return !slices.Contains(linkIDs, l.UUID) })
		if len(links) == 0 {
			return errors.New("the link left jdownloader's download list")
		}
		var done, total int64
		finished, statuses := true, []string{}
		for _, l := range links {
			done, total = done+l.BytesLoaded, total+l.BytesTotal
			finished = finished && l.Finished
			if l.Skipped {
				return fmt.Errorf("jdownloader skipped %s: %s", l.Name, l.Status)
			}
			if l.Status != "" {
				statuses = append(statuses, l.Status)
			}
		}
		progress(fetch.Progress{Downloaded: done, Total: total})
		if finished {
			return nil
		}
		status := strings.Join(statuses, ", ")
		switch {
		case !captchaStatus.MatchString(status):
			captchaSince = time.Time{}
		case captchaSince.IsZero():
			captchaSince = time.Now()
		case time.Since(captchaSince) > captchaLimit:
			return fmt.Errorf("%w: jdownloader is waiting on a captcha (%s)", fetch.ErrUnsupported, status)
		}
	}
}

// cleanUp removes the attempt's links from JDownloader, whatever happened. It runs after the
// job's context may be gone, so it has its own deadline.
func (f *Fetcher) cleanUp(downloading []int64, grabbed []GrabbedLink) {
	ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
	defer cancel()
	if len(downloading) > 0 {
		_ = f.jd.RemoveDownloads(ctx, downloading)
	}
	if len(grabbed) > 0 {
		_ = f.jd.RemoveGrabbed(ctx, ids(grabbed))
	}
}

// largestFile is the biggest finished file under dir: the download, not a sidecar file.
func largestFile(dir string) (string, error) {
	var best string
	var size int64 = -1
	err := filepath.WalkDir(dir, func(p string, d fs.DirEntry, err error) error {
		if err != nil || d.IsDir() || strings.HasSuffix(d.Name(), ".part") {
			return err
		}
		if info, err := d.Info(); err == nil && info.Size() > size {
			best, size = p, info.Size()
		}
		return nil
	})
	if err == nil && best == "" {
		err = fmt.Errorf("jdownloader finished but %s holds no file", dir)
	}
	return best, err
}

// move renames src to dst, copying when they are on different disks.
func move(src, dst string) error {
	err := os.Rename(src, dst)
	if !errors.Is(err, syscall.EXDEV) {
		return err
	}
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.Create(dst)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	if err := out.Close(); err != nil {
		return err
	}
	return os.Remove(src)
}
