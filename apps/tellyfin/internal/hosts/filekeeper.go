package hosts

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/cookiejar"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/fetch"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
)

// FileKeeper downloads filekeeper.net files (an XFileSharing site). With an API key it asks
// the API for a direct link. Without one, or when that fails, it does what a visitor does:
// open the file page, wait out its countdown, and post the download form, which redirects
// to a direct link. A page that wants a captcha or a password is fetch.ErrUnsupported:
// TellyFin does not solve captchas.
type FileKeeper struct {
	key  string
	base string // https://filekeeper.net, replaced in tests
	// wait sits out the page's countdown; replaced in tests.
	wait func(ctx context.Context, d time.Duration) error
}

func NewFileKeeper(apiKey string) *FileKeeper {
	return &FileKeeper{key: apiKey, base: "https://filekeeper.net", wait: sleep}
}

func (f *FileKeeper) Name() string { return "filekeeper" }

func (f *FileKeeper) CanFetch(loc media.Location) bool {
	return loc.Type == media.LocationHost && loc.Host == "filekeeper.net" && fileKeeperCode(loc.URL) != ""
}

func (f *FileKeeper) Fetch(ctx context.Context, loc media.Location, dest string, progress fetch.ProgressFunc) (fetch.Result, error) {
	code := fileKeeperCode(loc.URL)
	if code == "" {
		return fetch.Result{}, fmt.Errorf("%w: no filekeeper file code in %s", fetch.ErrUnsupported, loc.URL)
	}
	client := newClient()
	if f.key != "" {
		direct, err := f.apiLink(ctx, client, code)
		if err == nil {
			req, err := newRequest(ctx, direct)
			if err != nil {
				return fetch.Result{}, err
			}
			res, err := get(client, req, dest, progress)
			if err == nil || fetch.Skip(err) || ctx.Err() != nil {
				return res, err
			}
		}
		// The API failing is no reason to give up: the free page may still work.
	}
	direct, err := f.freeLink(ctx, client, f.base+"/"+code, progress)
	if err != nil {
		return fetch.Result{}, err
	}
	req, err := newRequest(ctx, direct)
	if err != nil {
		return fetch.Result{}, err
	}
	return get(client, req, dest, progress)
}

// apiLink asks the API for a direct link to the file.
func (f *FileKeeper) apiLink(ctx context.Context, client *http.Client, code string) (string, error) {
	q := url.Values{"key": {f.key}, "file_code": {code}}
	req, err := newRequest(ctx, f.base+"/api/file/direct_link?"+q.Encode())
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", userAgent)
	req.Header.Set("Authorization", "Bearer "+f.key)
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	defer resp.Body.Close()
	var body struct {
		Status int    `json:"status"`
		Msg    string `json:"msg"`
		Result struct {
			URL string `json:"url"`
		} `json:"result"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&body); err != nil {
		return "", fmt.Errorf("filekeeper api: %w", err)
	}
	if body.Status != 200 || body.Result.URL == "" {
		return "", fmt.Errorf("filekeeper api answered %d: %s", body.Status, body.Msg)
	}
	return body.Result.URL, nil
}

// countdownTag is the free page's form data: <div id="download-countdown" data-code=... >.
var countdownTag = regexp.MustCompile(`<div[^>]*id="download-countdown"[^>]*>`)

// freeLink walks the visitor's path to a direct link. The page sets a session cookie on the
// way through its redirects, so the client keeps cookies.
func (f *FileKeeper) freeLink(ctx context.Context, client *http.Client, pageURL string, progress fetch.ProgressFunc) (string, error) {
	client.Jar, _ = cookiejar.New(nil)
	req, err := newRequest(ctx, pageURL)
	if err != nil {
		return "", err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := client.Do(req)
	if err != nil {
		return "", err
	}
	html, _ := io.ReadAll(io.LimitReader(resp.Body, 2<<20))
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return "", statusError(req.URL.Host, resp.StatusCode)
	}
	page := resp.Request.URL.String() // where the redirects ended; the form posts back there

	tag := countdownTag.Find(html)
	if tag == nil {
		return "", fmt.Errorf("%w: filekeeper has no download form (file removed, or the page changed)", fetch.ErrGone)
	}
	attr := func(name string) string {
		m := regexp.MustCompile(`data-` + name + `="([^"]*)"`).FindSubmatch(tag)
		if m == nil {
			return ""
		}
		return string(m[1])
	}
	switch {
	case attr("has-captcha") == "true":
		return "", fmt.Errorf("%w: filekeeper wants a captcha", fetch.ErrUnsupported)
	case attr("has-password") == "true":
		return "", fmt.Errorf("%w: filekeeper file has a password", fetch.ErrUnsupported)
	case attr("code") == "":
		return "", errors.New("filekeeper: no file code on the page")
	}

	countdown, err := strconv.Atoi(attr("countdown"))
	if err != nil || countdown <= 0 {
		countdown = 5
	}
	progress(fetch.Progress{}) // the countdown is not a stall
	if err := f.wait(ctx, time.Duration(countdown+1)*time.Second); err != nil {
		return "", err
	}

	form := url.Values{"op": {"download2"}, "id": {attr("code")}, "rand": {attr("rand")},
		"referer": {attr("referer")}, "method_free": {attr("method")}, "down_direct": {"1"}}
	post, err := http.NewRequestWithContext(ctx, http.MethodPost, page, strings.NewReader(form.Encode()))
	if err != nil {
		return "", err
	}
	post.Header.Set("User-Agent", userAgent)
	post.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	post.Header.Set("Referer", page)
	noFollow := *client // the answer is a redirect to the file; read it instead of following
	noFollow.CheckRedirect = func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }
	resp, err = noFollow.Do(post)
	if err != nil {
		return "", err
	}
	resp.Body.Close()
	loc, err := resp.Location()
	if err != nil {
		return "", fmt.Errorf("filekeeper gave no download link (%s)", resp.Status)
	}
	return loc.String(), nil
}

// fileKeeperCode reads the file code from /<code>, /<code>/<name> or /preview/<code>.
func fileKeeperCode(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	parts := strings.FieldsFunc(u.Path, func(r rune) bool { return r == '/' })
	if len(parts) > 0 && parts[0] == "preview" {
		parts = parts[1:]
	}
	if len(parts) == 0 || !regexp.MustCompile(`^[A-Za-z0-9]+$`).MatchString(parts[0]) {
		return ""
	}
	return parts[0]
}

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
