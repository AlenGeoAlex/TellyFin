// Package hosts downloads from file hosts and direct links. Each host is one file, because
// each signs in its own way: Pixeldrain with an API key as basic auth, FileKeeper with an API
// key or its free countdown page, direct links with nothing. They share get, which
// downloads with grab (github.com/cavaliergopher/grab), resuming partial files.
package hosts

import (
	"context"
	"errors"
	"fmt"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/cavaliergopher/grab/v3"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/fetch"
)

// userAgent is a browser's: some hosts serve plain clients a different page, or none.
const userAgent = "Mozilla/5.0 (X11; Linux x86_64) AppleWebKit/537.36 (KHTML, like Gecko) Chrome/131.0 Safari/537.36"

// newClient is an HTTP client for one host. There is no overall timeout, as a big file takes
// as long as it takes; a host that stops sending is caught by the job's stall timeout.
func newClient() *http.Client {
	t := http.DefaultTransport.(*http.Transport).Clone()
	t.ResponseHeaderTimeout = time.Minute
	return &http.Client{Transport: t}
}

// get downloads req into dest with grab, which resumes a partial dest: it asks the server
// with HEAD whether it takes ranges, then requests only the missing bytes. Progress is read
// from grab once a second.
func get(client *http.Client, req *http.Request, dest string, progress fetch.ProgressFunc) (fetch.Result, error) {
	if req.Header.Get("User-Agent") == "" {
		req.Header.Set("User-Agent", userAgent)
	}
	g, err := grab.NewRequest(dest, req.URL.String())
	if err != nil {
		return fetch.Result{}, err
	}
	g.HTTPRequest = req
	g.BeforeCopy = checkResponse

	resp := (&grab.Client{HTTPClient: client, UserAgent: userAgent}).Do(g)
	tick := time.NewTicker(time.Second)
	defer tick.Stop()
	report := func() { progress(fetch.Progress{Downloaded: resp.BytesComplete(), Total: max(resp.Size(), 0)}) }
	for done := false; !done; {
		select {
		case <-resp.Done:
			done = true
		case <-tick.C:
			report()
		}
	}
	report()

	var res fetch.Result
	if resp.HTTPResponse != nil {
		res.Name = fileName(resp.HTTPResponse)
	}
	err = resp.Err()
	var code grab.StatusCodeError
	switch {
	case err == nil:
		return res, nil
	case errors.As(err, &code):
		return res, statusError(req.URL.Host, int(code))
	case errors.Is(err, grab.ErrBadLength) || errors.Is(err, errNotResumed):
		_ = os.Remove(dest) // the partial file cannot be continued; the next attempt starts over
	}
	return res, err
}

var errNotResumed = errors.New("server sent the whole file instead of the missing part")

// checkResponse runs before grab writes the body. It refuses a web page sent in place of a
// file, and a resume the server did not honor: grab appends after the partial file but does
// not check that the answer is the missing part (206), so a whole file would be appended.
func checkResponse(resp *grab.Response) error {
	h := resp.HTTPResponse
	if strings.HasPrefix(h.Header.Get("Content-Type"), "text/html") {
		return fmt.Errorf("%w: %s sent a web page, not a file", fetch.ErrGone, h.Request.URL.Host)
	}
	if resp.DidResume && h.StatusCode != http.StatusPartialContent {
		return errNotResumed
	}
	return nil
}

// statusError turns an unexpected status into an error: a missing file is gone, a refused
// one cannot be fetched unattended, anything else is worth retrying later.
func statusError(host string, code int) error {
	msg := fmt.Sprintf("%s answered %d %s", host, code, http.StatusText(code))
	switch code {
	case http.StatusNotFound, http.StatusGone:
		return fmt.Errorf("%w: %s", fetch.ErrGone, msg)
	case http.StatusUnauthorized, http.StatusForbidden:
		return fmt.Errorf("%w: %s", fetch.ErrUnsupported, msg)
	}
	return errors.New(msg)
}

// fileName is the name from Content-Disposition, else the last part of the URL path.
func fileName(resp *http.Response) string {
	if _, params, err := mime.ParseMediaType(resp.Header.Get("Content-Disposition")); err == nil {
		if name := params["filename"]; name != "" {
			return name
		}
	}
	if name, err := url.PathUnescape(path.Base(resp.Request.URL.Path)); err == nil && name != "/" && name != "." {
		return name
	}
	return ""
}

// newRequest builds a GET bound to ctx.
func newRequest(ctx context.Context, rawURL string) (*http.Request, error) {
	return http.NewRequestWithContext(ctx, http.MethodGet, rawURL, nil)
}

// sizeOf reads a Content-Length style header; 0 when missing.
func sizeOf(h http.Header, key string) int64 {
	n, _ := strconv.ParseInt(h.Get(key), 10, 64)
	return n
}
