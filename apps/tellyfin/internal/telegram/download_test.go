package telegram

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/gotd/td/bin"
	"github.com/gotd/td/tg"
	"golang.org/x/time/rate"
)

type countInvoker struct{ n int }

func (c *countInvoker) Invoke(context.Context, bin.Encoder, bin.Decoder) error { c.n++; return nil }

// File parts skip the pace; everything else waits for it.
func TestPaceExemptsFileParts(t *testing.T) {
	next := &countInvoker{}
	inv := pace(rate.Every(time.Hour), 1).Handle(next)
	ctx, cancel := context.WithTimeout(context.Background(), 200*time.Millisecond)
	defer cancel()

	if err := inv.Invoke(ctx, &tg.HelpGetConfigRequest{}, nil); err != nil {
		t.Fatal(err) // uses the one burst token
	}
	for range 50 {
		if err := inv.Invoke(ctx, &tg.UploadGetFileRequest{}, nil); err != nil {
			t.Fatalf("file part was paced: %v", err)
		}
	}
	if err := inv.Invoke(ctx, &tg.HelpGetConfigRequest{}, nil); err == nil {
		t.Fatal("second normal request was not paced")
	}
	if next.n != 51 {
		t.Fatalf("%d requests went through", next.n)
	}
}

func TestResumeOffset(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x.part")
	if got := resumeOffset(path, 10<<20); got != 0 {
		t.Fatalf("no file: %d", got)
	}
	if err := os.WriteFile(path, make([]byte, partSize*3+100), 0o600); err != nil {
		t.Fatal(err)
	}
	if got := resumeOffset(path, 10<<20); got != partSize*3 {
		t.Fatalf("partial: %d", got)
	}
	if got := resumeOffset(path, partSize*2); got != partSize*2 {
		t.Fatalf("longer than the file: %d", got)
	}
}
