package parse

import (
	"bufio"
	"context"
	"encoding/json"
	"io"
	"log/slog"
	"os"
	"reflect"
	"testing"
)

// The tests need a Python with guessit: TELLYFIN_TEST_PYTHON=/path/to/python go test ./internal/parse
func testParser(t *testing.T) *Parser {
	t.Helper()
	python := os.Getenv("TELLYFIN_TEST_PYTHON")
	if python == "" {
		t.Skip("TELLYFIN_TEST_PYTHON is not set")
	}
	p := New(python, slog.New(slog.NewTextHandler(io.Discard, nil)))
	t.Cleanup(p.Close)
	return p
}

type want struct {
	Kind      string   `json:"kind"`
	Title     string   `json:"title"`
	Year      int      `json:"year"`
	Season    int      `json:"season"`
	Episodes  []int    `json:"episodes"`
	Languages []string `json:"languages"`
}

// TestRealNames parses names from real channels (testdata/names.jsonl) and compares the
// parts identification relies on.
func TestRealNames(t *testing.T) {
	p := testParser(t)
	f, err := os.Open("testdata/names.jsonl")
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()

	s := bufio.NewScanner(f)
	n, bad := 0, 0
	for s.Scan() {
		var row struct {
			Name     string `json:"name"`
			Caption  string `json:"caption"`
			Want     want   `json:"want"`
			KnownBad string `json:"known_bad"`
		}
		if err := json.Unmarshal(s.Bytes(), &row); err != nil {
			t.Fatal(err)
		}
		r, err := p.Parse(context.Background(), row.Name, row.Caption)
		if err != nil {
			t.Fatalf("%q: %v", row.Name, err)
		}
		got := want{r.Kind, r.Title, r.Year, r.Season, r.Episodes, r.Languages}
		normalize(&got)
		normalize(&row.Want)
		n++
		if !reflect.DeepEqual(got, row.Want) {
			if row.KnownBad != "" {
				t.Logf("known mistake, %s: %q gives %+v", row.KnownBad, row.Name, got)
				continue
			}
			bad++
			t.Errorf("%q\n got  %+v\n want %+v", row.Name, got, row.Want)
		}
	}
	t.Logf("%d names, %d wrong", n, bad)
}

func normalize(w *want) {
	if len(w.Episodes) == 0 {
		w.Episodes = nil
	}
	if len(w.Languages) == 0 {
		w.Languages = nil
	}
}

func TestRecoversFromDeadChild(t *testing.T) {
	p := testParser(t)
	ctx := context.Background()
	if _, err := p.Parse(ctx, "Silo.S02E04.1080p.mkv", ""); err != nil {
		t.Fatal(err)
	}
	_ = p.child.cmd.Process.Kill()

	// The call that finds the child dead fails; the next one starts a new child.
	if _, err := p.Parse(ctx, "Troy.2004.720p.mkv", ""); err == nil {
		t.Log("the write raced the kill and still failed later; fine either way")
	}
	r, err := p.Parse(ctx, "Troy.2004.720p.mkv", "")
	if err != nil || r.Title != "Troy" || r.Year != 2004 {
		t.Fatalf("after restart: %+v, %v", r, err)
	}
}
