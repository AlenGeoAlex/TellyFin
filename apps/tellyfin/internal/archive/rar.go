package archive

import (
	"context"
	"errors"
	"fmt"
	"io"

	"github.com/nwaples/rardecode/v2"
)

// rarArchive reads RAR 4 and 5, including multi-volume (.partN.rar, .rar + .rNN) archives.
type rarArchive struct {
	path, password string
	entries        []Entry
}

func openRAR(path, password string) (Archive, error) {
	files, err := rardecode.List(path, rardecode.Password(password))
	if err != nil {
		return nil, rarError(err)
	}
	a := &rarArchive{path: path, password: password}
	for _, f := range files {
		if !f.IsDir {
			a.entries = append(a.entries, Entry{Name: f.Name, Size: f.UnPackedSize})
		}
	}
	return a, nil
}

func (a *rarArchive) Entries() []Entry { return a.entries }
func (a *rarArchive) Close() error     { return nil }

func (a *rarArchive) Walk(ctx context.Context, fn func(Entry, io.Reader) error) error {
	r, err := rardecode.OpenReader(a.path, rardecode.Password(a.password))
	if err != nil {
		return rarError(err)
	}
	defer r.Close()
	for {
		if err := ctx.Err(); err != nil {
			return err
		}
		h, err := r.Next()
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return rarError(err)
		}
		if h.IsDir {
			continue
		}
		if err := fn(Entry{Name: h.Name, Size: h.UnPackedSize}, r); err != nil {
			return rarError(err)
		}
	}
}

func rarError(err error) error {
	switch {
	case errors.Is(err, rardecode.ErrArchiveEncrypted), errors.Is(err, rardecode.ErrArchivedFileEncrypted),
		errors.Is(err, rardecode.ErrBadPassword):
		return fmt.Errorf("%w: %v", ErrPassword, err)
	case errors.Is(err, rardecode.ErrMultiVolume):
		return fmt.Errorf("%w: %v", ErrIncomplete, err)
	}
	return err
}
