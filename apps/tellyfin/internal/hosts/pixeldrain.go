package hosts

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/url"
	"regexp"

	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/fetch"
	"github.com/AlenGeoAlex/TellyFin/apps/tellyfin/internal/media"
)

// Pixeldrain downloads pixeldrain.com files through its API. With an API key (a premium
// account) it signs in with basic auth, an empty user and the key as password, which lifts
// the free speed and daily limits. Without one it downloads as a visitor.
type Pixeldrain struct {
	key    string
	client *http.Client
	api    string // https://pixeldrain.com/api, replaced in tests
}

func NewPixeldrain(apiKey string) *Pixeldrain {
	return &Pixeldrain{key: apiKey, client: newClient(), api: "https://pixeldrain.com/api"}
}

// pixeldrainID reads the file id from /u/<id> (the share page) or /api/file/<id>.
var pixeldrainID = regexp.MustCompile(`^/(?:u|api/file)/([A-Za-z0-9]+)`)

func (p *Pixeldrain) Name() string { return "pixeldrain" }

func (p *Pixeldrain) CanFetch(loc media.Location) bool {
	return loc.Type == media.LocationHost && (loc.Host == "pixeldrain.com" || loc.Host == "pixeldrain.net") &&
		p.id(loc.URL) != ""
}

func (p *Pixeldrain) Fetch(ctx context.Context, loc media.Location, dest string, progress fetch.ProgressFunc) (fetch.Result, error) {
	req, err := p.request(ctx, loc, "?download")
	if err != nil {
		return fetch.Result{}, err
	}
	return get(p.client, req, dest, progress)
}

// Describe asks the API for the file's name and size; a removed file is fetch.ErrGone.
func (p *Pixeldrain) Describe(ctx context.Context, loc media.Location) (fetch.Info, error) {
	req, err := p.request(ctx, loc, "/info")
	if err != nil {
		return fetch.Info{}, err
	}
	req.Header.Set("User-Agent", userAgent)
	resp, err := p.client.Do(req)
	if err != nil {
		return fetch.Info{}, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return fetch.Info{}, statusError(req.URL.Host, resp.StatusCode)
	}
	var info struct {
		Name string `json:"name"`
		Size int64  `json:"size"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&info); err != nil {
		return fetch.Info{}, fmt.Errorf("pixeldrain file info: %w", err)
	}
	return fetch.Info{Name: info.Name, Size: info.Size}, nil
}

// request is a GET of /file/<id><suffix>, signed in when there is a key.
func (p *Pixeldrain) request(ctx context.Context, loc media.Location, suffix string) (*http.Request, error) {
	id := p.id(loc.URL)
	if id == "" {
		return nil, fmt.Errorf("%w: no pixeldrain file id in %s", fetch.ErrUnsupported, loc.URL)
	}
	req, err := newRequest(ctx, p.api+"/file/"+id+suffix)
	if err != nil {
		return nil, err
	}
	if p.key != "" {
		req.SetBasicAuth("", p.key)
	}
	return req, nil
}

func (p *Pixeldrain) id(rawURL string) string {
	u, err := url.Parse(rawURL)
	if err != nil {
		return ""
	}
	if m := pixeldrainID.FindStringSubmatch(u.Path); m != nil {
		return m[1]
	}
	return ""
}
