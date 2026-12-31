package securityscan

import (
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"time"
)

const (
	stateFileMode = 0o600
	stateDirMode  = 0o755
)

// State is what this server remembers about its scan. It never holds the enrollment token.
type State struct {
	ScanID         string    `json:"scan_id"`
	Secret         string    `json:"secret,omitempty"`
	ServerName     string    `json:"server_name,omitempty"`
	DeadlineAt     time.Time `json:"deadline_at,omitzero"`
	AgentInstalled bool      `json:"agent_installed"`
}

// StateFile is the path of the file the State is kept in.
type StateFile string

// Load returns the state, or an error that is fs.ErrNotExist when no scan was started here.
func (f StateFile) Load() (State, error) {
	var state State
	raw, err := os.ReadFile(string(f))
	if err != nil {
		return state, err
	}
	if err := json.Unmarshal(raw, &state); err != nil {
		return state, fmt.Errorf("could not read %s: %w", f, err)
	}

	return state, nil
}

// Save replaces the state in one step, so a crash never leaves half a file.
func (f StateFile) Save(state State) error {
	raw, err := json.Marshal(state)
	if err != nil {
		return err
	}
	dir := filepath.Dir(string(f))
	if err := os.MkdirAll(dir, stateDirMode); err != nil {
		return err
	}
	draft, err := os.CreateTemp(dir, ".security-scan-*")
	if err != nil {
		return err
	}
	defer os.Remove(draft.Name()) //nolint:errcheck // gone after the rename
	if err := errors.Join(draft.Chmod(stateFileMode), writeAndClose(draft, raw)); err != nil {
		return err
	}

	return os.Rename(draft.Name(), string(f))
}

// Delete forgets the scan.
func (f StateFile) Delete() error {
	if err := os.Remove(string(f)); err != nil && !errors.Is(err, fs.ErrNotExist) {
		return err
	}

	return nil
}

func writeAndClose(file *os.File, content []byte) error {
	_, err := file.Write(content)

	return errors.Join(err, file.Close())
}
