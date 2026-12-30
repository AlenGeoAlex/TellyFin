package jdownloader

import (
	"context"
	"errors"
	"slices"
	"time"
)

// Folder is one folder as TellyFin and JDownloader each see it: they run in different
// containers, so the same directory has a different path in each.
type Folder struct {
	Local     string // as TellyFin sees it
	Container string // as JDownloader sees it
}

// ResolveTimeout bounds how long JDownloader may take to resolve links.
const ResolveTimeout = 3 * time.Minute

// pollEvery is how often JDownloader is asked how it is getting on; replaced in tests.
var pollEvery = 5 * time.Second

// Grab adds links to the link grabber and waits until JDownloader has resolved them: every
// link has a known availability, or the same links were seen twice. tick is called on every
// poll, so the caller can show it is alive. It returns the links found when time runs out,
// or an error if there are none.
func (c *Client) Grab(ctx context.Context, links, packageName, destination string, tick func()) ([]GrabbedLink, error) {
	job, err := c.AddLinks(ctx, links, packageName, destination)
	if err != nil {
		return nil, err
	}
	deadline := time.Now().Add(ResolveTimeout)
	var last []GrabbedLink
	for time.Now().Before(deadline) {
		if err := sleep(ctx, pollEvery); err != nil {
			return nil, err
		}
		tick()
		found, err := c.GrabbedLinks(ctx, job)
		if err != nil {
			return nil, err
		}
		resolved := len(found) > 0 && !slices.ContainsFunc(found, func(l GrabbedLink) bool { return l.Availability == "UNKNOWN" })
		if resolved || (len(found) > 0 && sameLinks(found, last)) {
			return found, nil
		}
		last = found
	}
	if len(last) > 0 {
		return last, nil
	}
	return nil, errors.New("jdownloader found no links in time")
}

func sameLinks(a, b []GrabbedLink) bool {
	return slices.EqualFunc(a, b, func(x, y GrabbedLink) bool { return x.UUID == y.UUID && x.Availability == y.Availability })
}

// ids returns the links' ids.
func ids[T interface{ id() int64 }](links []T) []int64 {
	out := make([]int64, len(links))
	for i, l := range links {
		out[i] = l.id()
	}
	return out
}

func (l GrabbedLink) id() int64  { return l.UUID }
func (l DownloadLink) id() int64 { return l.UUID }

func sleep(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
