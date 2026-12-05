package state

import (
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestOpenPullsRoundTrip(t *testing.T) {
	dir := filepath.Join(t.TempDir(), "state")
	if _, err := ReadOpenPulls(dir); !errors.Is(err, os.ErrNotExist) {
		t.Fatalf("no file: %v", err)
	}
	want := OpenPulls{At: time.Date(2026, 12, 5, 10, 0, 0, 0, time.UTC), Pulls: []OpenPull{{Task: "t", Number: 3, Title: "x", Draft: true, URL: "https://github.com/o/r/pull/3"}}}
	if err := WriteOpenPulls(dir, want); err != nil {
		t.Fatal(err)
	}
	got, err := ReadOpenPulls(dir)
	if err != nil || !got.At.Equal(want.At) || len(got.Pulls) != 1 || got.Pulls[0] != want.Pulls[0] {
		t.Errorf("got %+v, %v", got, err)
	}
	if fi, err := os.Stat(filepath.Join(dir, PullsFile)); err != nil || fi.Mode().Perm() != 0o600 {
		t.Errorf("file: %v, %v", fi, err)
	}
	// Written again whole: no leftover temporary file.
	if err := WriteOpenPulls(dir, OpenPulls{}); err != nil {
		t.Fatal(err)
	}
	if es, _ := os.ReadDir(dir); len(es) != 1 {
		t.Errorf("%d files in the state dir after two writes", len(es))
	}
}
