package archive

import (
	"context"
	"errors"
	"fmt"
	"io"
	"regexp"

	"github.com/bodgit/sevenzip"
)

// sevenZip reads 7z archives, including split ones (.7z.001, .7z.002, ...).
type sevenZip struct {
	r       *sevenzip.ReadCloser
	entries []Entry
}

func open7z(path, password string) (Archive, error) {
	r, err := sevenzip.OpenReaderWithPassword(path, password)
	if errors.Is(err, io.ErrUnexpectedEOF) && splitPart.MatchString(path) {
		return nil, fmt.Errorf("%w: %v", ErrIncomplete, err) // the parts end before the archive does
	}
	if err != nil {
		return nil, sevenZipError(err)
	}
	a := &sevenZip{r: r}
	for _, f := range r.File {
		if !f.FileInfo().IsDir() {
			a.entries = append(a.entries, Entry{Name: f.Name, Size: int64(f.UncompressedSize)})
		}
	}
	return a, nil
}

func (a *sevenZip) Entries() []Entry { return a.entries }
func (a *sevenZip) Close() error     { return a.r.Close() }

func (a *sevenZip) Walk(ctx context.Context, fn func(Entry, io.Reader) error) error {
	for _, f := range a.r.File {
		if err := ctx.Err(); err != nil {
			return err
		}
		if f.FileInfo().IsDir() {
			continue
		}
		rc, err := f.Open()
		if err != nil {
			return sevenZipError(err)
		}
		err = fn(Entry{Name: f.Name, Size: int64(f.UncompressedSize)}, rc)
		rc.Close()
		if err != nil {
			return sevenZipError(err)
		}
	}
	return nil
}

var splitPart = regexp.MustCompile(`(?i)\.7z\.\d+$`)

// sevenZipError: 7z has no password check, so a wrong password shows as a read error the
// library marks as involving encryption.
func sevenZipError(err error) error {
	var re *sevenzip.ReadError
	if errors.As(err, &re) && re.Encrypted {
		return fmt.Errorf("%w: %v", ErrPassword, err)
	}
	return err
}
