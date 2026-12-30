package hosts

import (
	"context"
	"fmt"
	"net/http"
	"net/url"
	"strings"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/fetch"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
)

// Direct downloads a plain link to a file, from any site, with no sign-in. It is the last
// resort, so it only takes media.LocationURL: links that no host claimed.
type Direct struct{ client *http.Client }

func NewDirect() *Direct { return &Direct{client: newClient()} }

func (d *Direct) Name() string { return "direct link" }

func (d *Direct) CanFetch(loc media.Location) bool {
	u, err := url.Parse(loc.URL)
	return loc.Type == media.LocationURL && err == nil && (u.Scheme == "http" || u.Scheme == "https")
}

func (d *Direct) Fetch(ctx context.Context, loc media.Location, dest string, progress fetch.ProgressFunc) (fetch.Result, error) {
	req, err := newRequest(ctx, loc.URL)
	if err != nil {
		return fetch.Result{}, err
	}
	return get(d.client, req, dest, progress)
}

// Describe sends a HEAD request for the name and size; a web page is not a file.
func (d *Direct) Describe(ctx context.Context, loc media.Location) (fetch.Info, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodHead, loc.URL, nil)
	if err != nil {
		return fetch.Info{}, err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := d.client.Do(req)
	if err != nil {
		return fetch.Info{}, err
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fetch.Info{}, statusError(req.URL.Host, resp.StatusCode)
	}
	if strings.HasPrefix(resp.Header.Get("Content-Type"), "text/html") {
		return fetch.Info{}, fmt.Errorf("%w: %s is a web page, not a file", fetch.ErrGone, loc.URL)
	}
	return fetch.Info{Name: fileName(resp), Size: sizeOf(resp.Header, "Content-Length")}, nil
}
