package state

import (
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"
)

// Lease records a human's persistent local checkout for one task.
// Leases live outside the engine Journal so daemon stale-run sweeps and non-purge
// undeploys never destroy uncommitted human work, and tasks can be reopened freely.
type Lease struct {
	LeaseID     string            `json:"lease_id"`
	Factory     string            `json:"factory"`
	Environment string            `json:"environment"`
	Tracker     string            `json:"tracker"`
	TaskID      string            `json:"task_id"`
	RootDir     string            `json:"root_dir"`
	WorkDir     string            `json:"work_dir"`
	RepoDirs    map[string]string `json:"repo_dirs,omitempty"`
	Branch      string            `json:"branch,omitempty"`
	OpenedAt    string            `json:"opened_at"`
}

func (s *StateDir) LeasesDir() string { return filepath.Join(s.root, "leases") }

func leaseFileName(tracker, taskID string) string {
	clean := func(v string) string {
		var b strings.Builder
		for _, r := range strings.ToLower(strings.TrimSpace(v)) {
			if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') || r == '-' || r == '_' {
				b.WriteRune(r)
			} else {
				b.WriteByte('-')
			}
		}
		if b.Len() == 0 {
			return "x"
		}
		return b.String()
	}
	return clean(tracker) + "--" + clean(taskID) + ".json"
}

func newLeaseID() string {
	var b [6]byte
	_, _ = rand.Read(b[:])
	return "lease-" + hex.EncodeToString(b[:])
}

func (s *StateDir) leasePath(tracker, taskID string) string {
	return filepath.Join(s.LeasesDir(), leaseFileName(tracker, taskID))
}

// AcquireLease records or idempotently refreshes a local human lease for (tracker, taskID).
func (s *StateDir) AcquireLease(l Lease) (Lease, error) {
	if strings.TrimSpace(l.TaskID) == "" {
		return Lease{}, errors.New("lease needs a task id")
	}
	if existing, ok, err := s.GetLease(l.Tracker, l.TaskID); err == nil && ok {
		l.LeaseID = existing.LeaseID
		if l.OpenedAt == "" {
			l.OpenedAt = existing.OpenedAt
		}
	}
	if l.LeaseID == "" {
		l.LeaseID = newLeaseID()
	}
	if l.Factory == "" {
		l.Factory = s.name
	}
	if l.OpenedAt == "" {
		l.OpenedAt = time.Now().UTC().Format(time.RFC3339)
	}
	dir := s.LeasesDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return Lease{}, err
	}
	b, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return Lease{}, err
	}
	tmp, err := os.CreateTemp(dir, "lease-*.tmp")
	if err != nil {
		return Lease{}, err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return Lease{}, err
	}
	if err := tmp.Close(); err != nil {
		return Lease{}, err
	}
	if err := os.Rename(tmp.Name(), s.leasePath(l.Tracker, l.TaskID)); err != nil {
		return Lease{}, err
	}
	return l, nil
}

// GetLease returns the active local lease for (tracker, taskID), if present.
func (s *StateDir) GetLease(tracker, taskID string) (Lease, bool, error) {
	b, err := os.ReadFile(s.leasePath(tracker, taskID))
	if errors.Is(err, os.ErrNotExist) {
		return Lease{}, false, nil
	}
	if err != nil {
		return Lease{}, false, err
	}
	var l Lease
	if err := json.Unmarshal(b, &l); err != nil {
		return Lease{}, false, fmt.Errorf("parse lease: %w", err)
	}
	return l, true, nil
}

// ReleaseLease removes the local lease for (tracker, taskID) and reports whether one existed.
func (s *StateDir) ReleaseLease(tracker, taskID string) (bool, error) {
	err := os.Remove(s.leasePath(tracker, taskID))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return true, nil
}

// IsTaskLeased reports whether (tracker, taskID) currently holds a local human lease.
func (s *StateDir) IsTaskLeased(tracker, taskID string) bool {
	_, err := os.Stat(s.leasePath(tracker, taskID))
	return err == nil
}

// ListLeases returns all active local leases sorted by (Tracker, TaskID).
func (s *StateDir) ListLeases() ([]Lease, error) {
	entries, err := os.ReadDir(s.LeasesDir())
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var out []Lease
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".json") {
			continue
		}
		b, err := os.ReadFile(filepath.Join(s.LeasesDir(), e.Name()))
		if err != nil {
			continue
		}
		var l Lease
		if json.Unmarshal(b, &l) == nil && l.TaskID != "" {
			out = append(out, l)
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Tracker != out[j].Tracker {
			return out[i].Tracker < out[j].Tracker
		}
		return out[i].TaskID < out[j].TaskID
	})
	return out, nil
}

// LeasedWorktreeRoots returns the set of RootDir paths currently protected by active leases.
func (s *StateDir) LeasedWorktreeRoots() map[string]bool {
	leases, err := s.ListLeases()
	if err != nil || len(leases) == 0 {
		return nil
	}
	roots := make(map[string]bool, len(leases))
	for _, l := range leases {
		if l.RootDir != "" {
			roots[filepath.Clean(l.RootDir)] = true
		}
	}
	return roots
}
