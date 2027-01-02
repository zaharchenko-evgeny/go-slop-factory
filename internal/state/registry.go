package state

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

// FactoryRecord is one factory known to this machine, whichever surface runs it.
type FactoryRecord struct {
	Name           string   `json:"name"`
	Description    string   `json:"description,omitempty"`
	Dir            string   `json:"dir"`
	DefaultSurface string   `json:"default_surface"`
	Surfaces       []string `json:"surfaces"`
	UpdatedAt      string   `json:"updated_at"`
}

// RegistryFile is the on-disk registry of factories, keyed by factory name.
type RegistryFile struct {
	Factories map[string]FactoryRecord `json:"factories"`
}

// RegistryPath is <statekit.BaseDir>/registry.json.
func RegistryPath() (string, error) {
	base, err := statekit.BaseDir()
	if err != nil {
		return "", err
	}
	return filepath.Join(base, "registry.json"), nil
}

// LoadRegistry reads the registry at path; a missing file is an empty registry.
func LoadRegistry(path string) (RegistryFile, error) {
	reg := RegistryFile{Factories: map[string]FactoryRecord{}}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return reg, nil
	}
	if err != nil {
		return reg, err
	}
	if err := json.Unmarshal(b, &reg); err != nil {
		return reg, fmt.Errorf("parse registry %s: %w", path, err)
	}
	if reg.Factories == nil {
		reg.Factories = map[string]FactoryRecord{}
	}
	return reg, nil
}

// SaveRegistry writes reg to path atomically.
func SaveRegistry(path string, reg RegistryFile) error {
	if reg.Factories == nil {
		reg.Factories = map[string]FactoryRecord{}
	}
	return WriteJSON(path, reg)
}

// WriteJSON writes v to path atomically (temp file + rename).
func WriteJSON(path string, v any) error {
	b, err := json.MarshalIndent(v, "", "  ")
	if err != nil {
		return err
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(dir, filepath.Base(path)+"-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), path)
}

// UpsertFactory records rec under rec.Name with an absolute Dir and sorted, deduplicated Surfaces.
// shortcut: load-modify-save is not locked across processes, add a flock if concurrent deploys race.
func UpsertFactory(path string, rec FactoryRecord) error {
	if rec.Name == "" {
		return errors.New("factory record needs a name")
	}
	if rec.Dir != "" {
		abs, err := filepath.Abs(rec.Dir)
		if err != nil {
			return err
		}
		rec.Dir = abs
	}
	seen := map[string]bool{}
	surfaces := []string{}
	for _, s := range rec.Surfaces {
		if s != "" && !seen[s] {
			seen[s] = true
			surfaces = append(surfaces, s)
		}
	}
	sort.Strings(surfaces)
	rec.Surfaces = surfaces
	if rec.UpdatedAt == "" {
		rec.UpdatedAt = time.Now().UTC().Format(time.RFC3339)
	}
	reg, err := LoadRegistry(path)
	if err != nil {
		return err
	}
	reg.Factories[rec.Name] = rec
	return SaveRegistry(path, reg)
}

// RemoveFactory drops name from the registry; removing an unknown name is a no-op.
func RemoveFactory(path, name string) error {
	reg, err := LoadRegistry(path)
	if err != nil {
		return err
	}
	if _, ok := reg.Factories[name]; !ok {
		return nil
	}
	delete(reg.Factories, name)
	return SaveRegistry(path, reg)
}
