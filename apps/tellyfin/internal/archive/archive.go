// Package archive opens RAR, 7z and zip archives, split into parts or not, with or without a
// password, and extracts chosen files. It uses pure Go readers (rardecode, sevenzip, a zip
// reader with decryption), so no unrar or 7z binary is needed.
package archive

import (
	"context"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

var (
	// ErrPassword means the archive is encrypted and the password is missing or wrong.
	ErrPassword = errors.New("archive: password missing or wrong")
	// ErrIncomplete means a part of a split archive is missing.
	ErrIncomplete = errors.New("archive: a part is missing")
)

// Entry is a file in an archive.
type Entry struct {
	Name string // path inside the archive, '/'-separated
	Size int64
}

// Archive is an open archive. Walk visits the files in archive order; it is the only way
// to read them, since RAR reads front to back.
type Archive interface {
	Entries() []Entry
	// Walk calls fn for each file; fn reads r to extract it or returns without reading to
	// skip it. Returning an error stops the walk.
	Walk(ctx context.Context, fn func(e Entry, r io.Reader) error) error
	Close() error
}

// Part is how a file name takes part in a split archive.
type Part struct {
	Set   string // the archive's name without part numbering, e.g. "Show.S01"
	Index int    // 1 for the first part (or the only one)
}

var partNames = []struct {
	re    *regexp.Regexp
	index func(m []string) int
}{
	{regexp.MustCompile(`(?i)^(.+)\.part0*(\d+)\.rar$`), func(m []string) int { return atoi(m[2]) }},
	{regexp.MustCompile(`(?i)^(.+)\.r(\d\d)$`), func(m []string) int { return atoi(m[2]) + 2 }}, // .rar, then .r00, .r01, ...
	{regexp.MustCompile(`(?i)^(.+)\.rar$`), func([]string) int { return 1 }},
	{regexp.MustCompile(`(?i)^(.+)\.7z\.0*(\d+)$`), func(m []string) int { return atoi(m[2]) }},
	{regexp.MustCompile(`(?i)^(.+)\.7z$`), func([]string) int { return 1 }},
	{regexp.MustCompile(`(?i)^(.+)\.zip$`), func([]string) int { return 1 }},
}

// PartOf says which archive a file name belongs to; ok is false for a file that is not an
// archive (part).
func PartOf(name string) (p Part, ok bool) {
	for _, n := range partNames {
		if m := n.re.FindStringSubmatch(name); m != nil {
			return Part{Set: m[1], Index: n.index(m)}, true
		}
	}
	return Part{}, false
}

func atoi(s string) int { n, _ := strconv.Atoi(s); return n }

// First returns the part an archive is opened from: the lowest numbered of names.
func First(names []string) string {
	sorted := slices.Clone(names)
	slices.SortFunc(sorted, func(a, b string) int {
		pa, _ := PartOf(a)
		pb, _ := PartOf(b)
		return pa.Index - pb.Index
	})
	if len(sorted) == 0 {
		return ""
	}
	return sorted[0]
}

// Open opens the archive whose first part is at path; the other parts must be beside it.
// password may be empty.
func Open(path, password string) (Archive, error) {
	lower := strings.ToLower(path)
	var a Archive
	var err error
	switch {
	case strings.HasSuffix(lower, ".rar"):
		a, err = openRAR(path, password)
	case strings.HasSuffix(lower, ".zip"):
		a, err = openZip(path, password)
	case strings.Contains(lower, ".7z"):
		a, err = open7z(path, password)
	default:
		return nil, fmt.Errorf("archive: %s is not a RAR, 7z or zip file", filepath.Base(path))
	}
	if errors.Is(err, os.ErrNotExist) {
		err = fmt.Errorf("%w: %v", ErrIncomplete, err)
	}
	return a, err
}

// probeSize is how much of a file Check decompresses: enough for a wrong password to show
// as garbage the decoder rejects, without reading a whole film.
const probeSize = 1 << 20

// Check opens the archive with password and reads the start of its first file, which
// fails for a wrong password even where the format has no quick password check.
func Check(ctx context.Context, path, password string) error {
	a, err := Open(path, password)
	if err != nil {
		return err
	}
	defer a.Close()
	errDone := errors.New("done")
	err = a.Walk(ctx, func(_ Entry, r io.Reader) error {
		if _, err := io.CopyN(io.Discard, r, probeSize); err != nil && !errors.Is(err, io.EOF) {
			return err
		}
		return errDone
	})
	if errors.Is(err, errDone) {
		return nil
	}
	return err
}

// Extract writes the files keep accepts into dir, flat (folders inside the archive are
// dropped), and returns their paths. progress gets the bytes written so far.
func Extract(ctx context.Context, a Archive, dir string, keep func(Entry) bool, progress func(done int64)) ([]string, error) {
	var out []string
	var done int64
	err := a.Walk(ctx, func(e Entry, r io.Reader) error {
		if !keep(e) {
			return nil
		}
		path := filepath.Join(dir, filepath.Base(filepath.FromSlash(e.Name)))
		f, err := os.Create(path)
		if err != nil {
			return err
		}
		_, err = io.Copy(f, &counting{r: r, ctx: ctx, add: func(n int) { done += int64(n); progress(done) }})
		if cerr := f.Close(); err == nil {
			err = cerr
		}
		if err != nil {
			return fmt.Errorf("%s: %w", e.Name, err)
		}
		out = append(out, path)
		return nil
	})
	return out, err
}

// counting reports bytes read and stops when ctx ends.
type counting struct {
	r   io.Reader
	ctx context.Context
	add func(int)
}

func (c *counting) Read(p []byte) (int, error) {
	if err := c.ctx.Err(); err != nil {
		return 0, err
	}
	n, err := c.r.Read(p)
	c.add(n)
	return n, err
}
