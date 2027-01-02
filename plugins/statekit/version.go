package statekit

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"time"
)

// VersionState says which version of the definition the daemon runs, or ran last.
type VersionState struct {
	Dir     string    `json:"dir"`
	Version string    `json:"version,omitempty"`
	Since   time.Time `json:"since"`
	// Refused is why the daemon keeps that version instead of a newer one.
	Refused *RefusedVersion `json:"refused,omitempty"`
}

// RefusedVersion is a version that the daemon did not change to.
type RefusedVersion struct {
	Version string    `json:"version,omitempty"` // empty when the version could not be read at all
	Error   string    `json:"error"`
	At      time.Time `json:"at"`
}

// WriteVersion records st for status commands and for the next start.
func (s *StateDir) WriteVersion(st VersionState) error {
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	return s.replace("version.json", append(data, '\n'))
}

// ReadVersion returns what WriteVersion recorded last; a factory that never ran has an empty one.
func (s *StateDir) ReadVersion() (VersionState, error) {
	var st VersionState
	raw, err := os.ReadFile(s.File("version.json"))
	if errors.Is(err, os.ErrNotExist) {
		return st, nil
	}
	if err == nil {
		err = json.Unmarshal(raw, &st)
	}
	if err != nil {
		return st, fmt.Errorf("read the version of %s: %w", s.name, err)
	}
	return st, nil
}

// SetDeployed names the copy of the definition that a daemon should run from now on.
func (s *StateDir) SetDeployed(dir string) error { return s.replace("deployed", []byte(dir+"\n")) }

// Deployed returns the copy that SetDeployed named, "" for none.
func (s *StateDir) Deployed() (string, error) {
	raw, err := os.ReadFile(s.File("deployed"))
	if errors.Is(err, os.ErrNotExist) {
		return "", nil
	}
	return strings.TrimSpace(string(raw)), err
}

// replace writes a file of the state directory atomically.
func (s *StateDir) replace(name string, data []byte) error {
	tmp, err := os.CreateTemp(s.root, name+"-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		return errors.Join(err, tmp.Close())
	}
	if err := errors.Join(tmp.Chmod(0o644), tmp.Close()); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(s.root, name))
}
