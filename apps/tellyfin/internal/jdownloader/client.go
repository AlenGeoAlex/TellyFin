// Package jdownloader talks to JDownloader 2's local API (the "deprecated" HTTP API on port
// 3128, as the jlesage/jdownloader-2 image serves it). TellyFin uses JDownloader for two
// things: decrypting DLC containers into host links, and as the last-resort host for links
// no native host handles.
package jdownloader

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"strings"
	"time"
)

// Client calls one JDownloader instance.
type Client struct {
	base string
	http *http.Client
}

func NewClient(baseURL string) *Client {
	return &Client{base: strings.TrimRight(baseURL, "/"), http: &http.Client{Timeout: 30 * time.Second}}
}

// GrabbedLink is a link in the link grabber: found, checked, not downloading.
type GrabbedLink struct {
	UUID         int64  `json:"uuid"`
	PackageUUID  int64  `json:"packageUUID"`
	Host         string `json:"host"`
	Name         string `json:"name"`
	URL          string `json:"url"`
	Availability string `json:"availability"` // ONLINE, OFFLINE, UNKNOWN, TEMP_UNKNOWN
	BytesTotal   int64  `json:"bytesTotal"`
}

// DownloadLink is a link in the download list.
type DownloadLink struct {
	UUID        int64  `json:"uuid"`
	PackageUUID int64  `json:"packageUUID"`
	Host        string `json:"host"`
	Name        string `json:"name"`
	Status      string `json:"status"`
	BytesLoaded int64  `json:"bytesLoaded"`
	BytesTotal  int64  `json:"bytesTotal"`
	Speed       int64  `json:"speed"`
	Finished    bool   `json:"finished"`
	Running     bool   `json:"running"`
	Skipped     bool   `json:"skipped"`
}

// AddLinks puts links (several separated by newlines; a file:// URL of a DLC works too) into
// the link grabber as one package, without starting them, and returns the crawl job's id.
func (c *Client) AddLinks(ctx context.Context, links, packageName, destination string) (int64, error) {
	body := map[string]any{
		"assignJobID": true, "autostart": false, "links": links, "packageName": packageName,
		"overwritePackagizerRules": true, "sourceUrl": "", "dataURLs": []string{},
	}
	if destination != "" {
		body["destinationFolder"] = destination
	}
	var out struct {
		Data struct {
			ID int64 `json:"id"`
		} `json:"data"`
	}
	if err := c.post(ctx, "/linkgrabberv2/addLinks", body, &out); err != nil {
		return 0, err
	}
	return out.Data.ID, nil
}

// GrabbedLinks lists the link grabber's links that a crawl job found.
func (c *Client) GrabbedLinks(ctx context.Context, jobID int64) ([]GrabbedLink, error) {
	query := map[string]any{"jobUUIDs": []int64{jobID}, "status": true, "availability": true, "url": true,
		"name": true, "host": true, "bytesTotal": true, "enabled": true, "maxResults": 1000, "startAt": 0}
	var out struct {
		Data []GrabbedLink `json:"data"`
	}
	return out.Data, c.post(ctx, "/linkgrabberv2/queryLinks", query, &out)
}

// DownloadLinks lists the download list.
func (c *Client) DownloadLinks(ctx context.Context) ([]DownloadLink, error) {
	query := map[string]any{"host": true, "name": true, "status": true, "bytesLoaded": true, "bytesTotal": true,
		"speed": true, "finished": true, "running": true, "skipped": true, "enabled": true, "maxResults": 1000, "startAt": 0}
	var out struct {
		Data []DownloadLink `json:"data"`
	}
	return out.Data, c.post(ctx, "/downloadsV2/queryLinks", query, &out)
}

// MoveToDownloads moves grabbed links to the download list.
func (c *Client) MoveToDownloads(ctx context.Context, linkIDs []int64) error {
	return c.getIDs(ctx, "/linkgrabberv2/moveToDownloadlist", linkIDs)
}

// RemoveGrabbed removes links from the link grabber.
func (c *Client) RemoveGrabbed(ctx context.Context, linkIDs []int64) error {
	return c.getIDs(ctx, "/linkgrabberv2/removeLinks", linkIDs)
}

// RemoveDownloads removes links from the download list (not their files).
func (c *Client) RemoveDownloads(ctx context.Context, linkIDs []int64) error {
	return c.getIDs(ctx, "/downloadsV2/removeLinks", linkIDs)
}

// StartDownloads starts the download list.
func (c *Client) StartDownloads(ctx context.Context) error {
	return c.do(ctx, http.MethodGet, c.base+"/downloadcontroller/start", nil, nil)
}

// getIDs calls an endpoint that takes link ids. This API only accepts them as query
// parameters holding JSON arrays; a JSON body fails with a 500.
func (c *Client) getIDs(ctx context.Context, path string, linkIDs []int64) error {
	ids, _ := json.Marshal(linkIDs)
	q := url.Values{"linkIds": {string(ids)}, "packageIds": {"[]"}}
	return c.do(ctx, http.MethodGet, c.base+path+"?"+q.Encode(), nil, nil)
}

func (c *Client) post(ctx context.Context, path string, body, out any) error {
	raw, err := json.Marshal(body)
	if err != nil {
		return err
	}
	return c.do(ctx, http.MethodPost, c.base+path, raw, out)
}

func (c *Client) do(ctx context.Context, method, rawURL string, body []byte, out any) error {
	req, err := http.NewRequestWithContext(ctx, method, rawURL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.http.Do(req)
	if err != nil {
		return fmt.Errorf("jdownloader: %w", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		msg, _ := io.ReadAll(io.LimitReader(resp.Body, 300))
		return fmt.Errorf("jdownloader %s answered %s: %s", req.URL.Path, resp.Status, strings.TrimSpace(string(msg)))
	}
	if out == nil {
		return nil
	}
	if err := json.NewDecoder(resp.Body).Decode(out); err != nil {
		return fmt.Errorf("jdownloader %s: %w", req.URL.Path, err)
	}
	return nil
}
