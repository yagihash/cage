package state

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"time"
)

// PullsFile is where the dispatcher keeps the open pull requests of the
// tasks, in the state directory, for the screen to read (ADR-076: the
// screen reads files only).
const PullsFile = "pulls.json"

// OpenPull is a pull request of a task that is open (a draft or ready), as
// the dispatcher last read it.
type OpenPull struct {
	Task   string `json:"task"`
	Number int    `json:"number"`
	Title  string `json:"title"`
	Draft  bool   `json:"draft"`
	URL    string `json:"url"`
}

// OpenPulls are the open pull requests of the started tasks, and when the
// dispatcher read them.
type OpenPulls struct {
	At    time.Time  `json:"at"`
	Pulls []OpenPull `json:"pulls"`
}

// WriteOpenPulls writes p to the state directory dir, whole or not at all.
func WriteOpenPulls(dir string, p OpenPulls) error {
	b, err := json.Marshal(p)
	if err != nil {
		return err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, "."+PullsFile+".*")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(dir, PullsFile))
}

// ReadOpenPulls reads what WriteOpenPulls wrote in dir. No file is an error
// that is os.ErrNotExist (the dispatcher has not run yet).
func ReadOpenPulls(dir string) (OpenPulls, error) {
	var p OpenPulls
	b, err := os.ReadFile(filepath.Join(dir, PullsFile))
	if err != nil {
		return p, err
	}
	if err := json.Unmarshal(b, &p); err != nil {
		return OpenPulls{}, errors.New(PullsFile + ": " + err.Error())
	}
	return p, nil
}
