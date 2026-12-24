package main

import (
	"encoding/json"
	"errors"
	"io/fs"
	"os"
	"path/filepath"
	"sync"
	"time"
)

type RunInfo struct {
	At          time.Time `json:"at"`
	Trigger     string    `json:"trigger"`
	OK          bool      `json:"ok"`
	Error       string    `json:"error,omitempty"`
	Warning     string    `json:"warning,omitempty"`
	SizeBytes   int64     `json:"sizeBytes"`
	DurationSec float64   `json:"durationSec"`
	DriveURL    string    `json:"driveUrl,omitempty"`
}

// State is persisted to <stateDir>/state.json. It contains the Google refresh token.
type State struct {
	RefreshToken    string   `json:"refreshToken,omitempty"`
	AccountEmail    string   `json:"accountEmail,omitempty"`
	FolderID        string   `json:"folderId,omitempty"`
	ReconnectNeeded bool     `json:"reconnectNeeded,omitempty"`
	LastRun         *RunInfo `json:"lastRun,omitempty"`
}

type stateStore struct {
	mu   sync.Mutex
	path string
	s    State
}

func loadState(dir string) (*stateStore, error) {
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return nil, err
	}

	st := &stateStore{path: filepath.Join(dir, "state.json")}

	data, err := os.ReadFile(st.path)
	switch {
	case err == nil:
		if err := json.Unmarshal(data, &st.s); err != nil {
			return nil, err
		}
	case errors.Is(err, fs.ErrNotExist):
	default:
		return nil, err
	}

	return st, nil
}

func (s *stateStore) get() State {
	s.mu.Lock()
	defer s.mu.Unlock()

	return copyState(s.s)
}

func (s *stateStore) update(fn func(*State)) error {
	s.mu.Lock()
	defer s.mu.Unlock()

	next := copyState(s.s)
	fn(&next)

	data, err := json.MarshalIndent(next, "", "  ")
	if err != nil {
		return err
	}

	tmp, err := os.CreateTemp(filepath.Dir(s.path), "state-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())

	if err := tmp.Chmod(0o600); err != nil {
		tmp.Close()
		return err
	}
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Rename(tmp.Name(), s.path); err != nil {
		return err
	}

	s.s = next
	return nil
}

func copyState(s State) State {
	if s.LastRun != nil {
		r := *s.LastRun
		s.LastRun = &r
	}
	return s
}
