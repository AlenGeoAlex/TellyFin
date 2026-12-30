package archive

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestPartOfAndFirst(t *testing.T) {
	for name, want := range map[string]Part{
		"Show.S01.part01.rar": {"Show.S01", 1},
		"Show.S01.part12.rar": {"Show.S01", 12},
		"Show.S01.rar":        {"Show.S01", 1},
		"Show.S01.r00":        {"Show.S01", 2},
		"Show.S01.r11":        {"Show.S01", 13},
		"Film.7z.003":         {"Film", 3},
		"Film.7z":             {"Film", 1},
		"Film.zip":            {"Film", 1},
	} {
		if got, ok := PartOf(name); !ok || got != want {
			t.Errorf("%s: %+v %v", name, got, ok)
		}
	}
	if _, ok := PartOf("Film.mkv"); ok {
		t.Error("a video counted as an archive part")
	}
	if got := First([]string{"S.part3.rar", "S.part10.rar", "S.part1.rar"}); got != "S.part1.rar" {
		t.Errorf("first %q", got)
	}
	if got := First([]string{"S.r01", "S.r00", "S.rar"}); got != "S.rar" {
		t.Errorf("first %q", got)
	}
}

func TestZipPassword(t *testing.T) {
	ctx := context.Background()
	for _, pw := range []string{"", "wrong"} {
		if err := Check(ctx, "testdata/locked.zip", pw); !errors.Is(err, ErrPassword) {
			t.Errorf("password %q: %v", pw, err)
		}
	}
	if err := Check(ctx, "testdata/locked.zip", "secret"); err != nil {
		t.Fatal(err)
	}
	if err := Check(ctx, "testdata/open.zip", "anything"); err != nil {
		t.Fatalf("a password on an open zip: %v", err)
	}
}

func TestExtractChosenFiles(t *testing.T) {
	a, err := Open("testdata/locked.zip", "secret")
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	dir := t.TempDir()
	var last int64
	got, err := Extract(context.Background(), a, dir,
		func(e Entry) bool { return strings.HasSuffix(e.Name, "E02.mkv") || strings.Contains(e.Name, "sample") },
		func(n int64) { last = n })
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || filepath.Base(got[1]) != "show-sample.mkv" { // folders inside are dropped
		t.Fatalf("extracted %v", got)
	}
	if b, _ := os.ReadFile(got[0]); string(b) != "episode two bytes" || last != 18 {
		t.Fatalf("content %q, progress %d", b, last)
	}
}

func TestSevenZip(t *testing.T) {
	ctx := context.Background()
	if err := Check(ctx, "testdata/t4.7z", "wrong"); !errors.Is(err, ErrPassword) {
		t.Errorf("wrong password: %v", err)
	}
	if err := Check(ctx, "testdata/t4.7z", ""); !errors.Is(err, ErrPassword) {
		t.Errorf("no password: %v", err)
	}
	if err := Check(ctx, "testdata/t4.7z", "password"); err != nil {
		t.Fatal(err)
	}
	// A split archive opens from its first part, the rest found beside it.
	a, err := Open("testdata/multi.7z.001", "")
	if err != nil {
		t.Fatal(err)
	}
	defer a.Close()
	got, err := Extract(ctx, a, t.TempDir(), func(e Entry) bool { return e.Name == "10" }, func(int64) {})
	if err != nil || len(got) != 1 {
		t.Fatalf("%v %v", got, err)
	}
	if info, _ := os.Stat(got[0]); info.Size() != 3987 {
		t.Fatalf("size %d", info.Size())
	}
}

func TestMissingPart(t *testing.T) {
	dir := t.TempDir()
	for _, n := range []string{"multi.7z.001", "multi.7z.002"} {
		b, _ := os.ReadFile(filepath.Join("testdata", n))
		_ = os.WriteFile(filepath.Join(dir, n), b, 0o600)
	}
	a, err := Open(filepath.Join(dir, "multi.7z.001"), "")
	if err == nil {
		err = Check(context.Background(), filepath.Join(dir, "multi.7z.001"), "")
		a.Close()
	}
	if !errors.Is(err, ErrIncomplete) {
		t.Fatalf("a split archive with parts missing: %v", err)
	}
}
