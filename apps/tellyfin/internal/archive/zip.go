package archive

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/yeka/zip"
)

// zipArchive reads zip files, including ZipCrypto and AES encrypted ones (the standard
// library reads neither). Split zips (.z01) are not supported.
type zipArchive struct {
	r        *zip.ReadCloser
	password string
	entries  []Entry
}

func openZip(path, password string) (Archive, error) {
	r, err := zip.OpenReader(path)
	if err != nil {
		return nil, err
	}
	a := &zipArchive{r: r, password: password}
	for _, f := range r.File {
		if !f.FileInfo().IsDir() {
			a.entries = append(a.entries, Entry{Name: f.Name, Size: int64(f.UncompressedSize64)})
		}
	}
	return a, nil
}

func (a *zipArchive) Entries() []Entry { return a.entries }
func (a *zipArchive) Close() error     { return a.r.Close() }

func (a *zipArchive) Walk(ctx context.Context, fn func(Entry, io.Reader) error) error {
	for _, f := range a.r.File {
		if err := ctx.Err(); err != nil {
			return err
		}
		if f.FileInfo().IsDir() {
			continue
		}
		if f.IsEncrypted() {
			if a.password == "" {
				return fmt.Errorf("%w: %s is encrypted", ErrPassword, f.Name)
			}
			f.SetPassword(a.password)
		}
		rc, err := f.Open()
		if err != nil {
			return zipError(err)
		}
		err = fn(Entry{Name: f.Name, Size: int64(f.UncompressedSize64)}, rc)
		rc.Close()
		if f.IsEncrypted() && errors.Is(err, zip.ErrChecksum) {
			// ZipCrypto checks only one byte of the password up front, so 1 wrong password
			// in 256 gets through and shows as a bad checksum instead.
			return fmt.Errorf("%w: %v", ErrPassword, err)
		}
		if err != nil {
			return zipError(err)
		}
	}
	return nil
}

func zipError(err error) error {
	if errors.Is(err, zip.ErrPassword) || errors.Is(err, zip.ErrDecryption) {
		return fmt.Errorf("%w: %v", ErrPassword, err)
	}
	return err
}
