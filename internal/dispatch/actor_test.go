package dispatch

import (
	"bytes"
	"context"
	"log/slog"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/yagihash/cage/internal/notice"
	"github.com/yagihash/cage/internal/state"
)

func TestFileNotifierWritesTheLogAndTheFile(t *testing.T) {
	var logs bytes.Buffer
	path := filepath.Join(t.TempDir(), "state", notice.File)
	at := time.Date(2026, 12, 13, 10, 0, 0, 0, time.UTC)
	n := FileNotifier{LogNotifier: LogNotifier{slog.New(slog.NewTextHandler(&logs, nil))}, Path: path, Now: func() time.Time { return at }}
	n.Notify(context.Background(), state.Task{Name: "add-x", Title: "T"}, notice.DesignQuestion, "which one?")
	got, err := notice.Read(path, time.Time{})
	if err != nil || len(got) != 1 || got[0].Task != "add-x" || got[0].Kind != notice.DesignQuestion || got[0].Text != "which one?" || !got[0].Time.Equal(at) {
		t.Errorf("file: %v, %v", got, err)
	}
	if !strings.Contains(logs.String(), "which one?") {
		t.Errorf("log: %s", logs.String())
	}
	// A file that cannot be written does not lose the log's line.
	logs.Reset()
	FileNotifier{LogNotifier: LogNotifier{slog.New(slog.NewTextHandler(&logs, nil))}, Path: filepath.Join(path, "x", "y")}.
		Notify(context.Background(), state.Task{Name: "t"}, notice.ReviewStuck, "stuck")
	if !strings.Contains(logs.String(), "stuck") || !strings.Contains(logs.String(), "cannot write the notice") {
		t.Errorf("log: %s", logs.String())
	}
}
