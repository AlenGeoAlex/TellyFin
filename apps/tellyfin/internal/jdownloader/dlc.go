package jdownloader

import (
	"context"
	"fmt"
	"math"
	"net/url"
	"path"
	"path/filepath"
	"regexp"
	"slices"
	"time"
)

// DLC opens DLC containers: the file goes into the shared folder, JDownloader decrypts it
// into host links (it holds the keys; DLC is not a format TellyFin can read), and the links
// are grouped into files.
type DLC struct {
	jd     *Client
	shared Folder
}

func NewDLC(jd *Client, shared Folder) *DLC { return &DLC{jd: jd, shared: shared} }

// Dir is where to write a DLC file before opening it.
func (d *DLC) Dir() string { return d.shared.Local }

// File is one file a DLC holds, with a link to it on each host that has it.
type File struct {
	Name    string
	Size    int64 // 0 when no host said
	Mirrors []GrabbedLink
}

// Open decrypts the DLC file at path (inside Dir) and returns its files with their online
// mirrors. The links are taken out of JDownloader's link grabber again: TellyFin downloads
// them itself, and only hands a link back to JDownloader for a host it has no code for.
func (d *DLC) Open(ctx context.Context, file string, tick func()) ([]File, error) {
	inJD := path.Join(d.shared.Container, filepath.Base(file))
	links, err := d.jd.Grab(ctx, (&url.URL{Scheme: "file", Path: inJD}).String(),
		fmt.Sprintf("tellyfin-dlc-%d", time.Now().UnixNano()), "", tick)
	if len(links) > 0 {
		defer func() {
			ctx, cancel := context.WithTimeout(context.Background(), 30*time.Second)
			defer cancel()
			_ = d.jd.RemoveGrabbed(ctx, ids(links))
		}()
	}
	if err != nil {
		return nil, err
	}
	return groupMirrors(links), nil
}

// fileName is a name with an extension: one JDownloader resolved, not a placeholder such
// as a link's id.
var fileName = regexp.MustCompile(`(?i)\.[a-z0-9]{2,4}$`)

// sizeTolerance: hosts round sizes (filekeeper and send.now report the same rounded value),
// so a link is matched by size exactly first, then within this fraction.
const sizeTolerance = 0.0001

// groupMirrors groups a DLC's online links into files. A DLC lists each file once per host:
// links with the same resolved name are one file. A link whose name JDownloader could not
// resolve joins the one file whose size matches it, or is left out.
func groupMirrors(links []GrabbedLink) []File {
	var files []File
	var unnamed []GrabbedLink
	for _, l := range links {
		switch {
		case l.Availability == "OFFLINE":
		case !fileName.MatchString(l.Name):
			unnamed = append(unnamed, l)
		default:
			i := slices.IndexFunc(files, func(f File) bool { return f.Name == l.Name })
			if i < 0 {
				files = append(files, File{Name: l.Name})
				i = len(files) - 1
			}
			files[i].Mirrors = append(files[i].Mirrors, l)
			files[i].Size = max(files[i].Size, l.BytesTotal)
		}
	}
	for _, l := range unnamed {
		if l.BytesTotal <= 0 {
			continue
		}
		for _, tolerance := range []float64{0, sizeTolerance} {
			var match []int
			for i, f := range files {
				if f.Size > 0 && math.Abs(float64(f.Size-l.BytesTotal))/float64(f.Size) <= tolerance {
					match = append(match, i)
				}
			}
			if len(match) == 1 {
				files[match[0]].Mirrors = append(files[match[0]].Mirrors, l)
				break
			}
			if len(match) > 1 {
				break
			}
		}
	}
	return files
}
