package statekit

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
	"syscall"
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

// LeasePath returns the path to the lease file for (tracker, taskID).
func (s *StateDir) LeasePath(tracker, taskID string) string {
	return filepath.Join(s.LeasesDir(), leaseFileName(tracker, taskID))
}

// AcquireLease records or idempotently refreshes a local human lease for (tracker, taskID).
func (s *StateDir) AcquireLease(l Lease) (Lease, error) {
	if strings.TrimSpace(l.TaskID) == "" {
		return Lease{}, errors.New("lease needs a task id")
	}
	dir := s.LeasesDir()
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return Lease{}, fmt.Errorf("create leases dir: %w", err)
	}
	unlock, err := s.lockLease(l.Tracker, l.TaskID)
	if err != nil {
		return Lease{}, err
	}
	defer unlock()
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
	b, err := json.MarshalIndent(l, "", "  ")
	if err != nil {
		return Lease{}, fmt.Errorf("encode lease: %w", err)
	}
	tmp, err := os.CreateTemp(dir, "lease-*.tmp")
	if err != nil {
		return Lease{}, fmt.Errorf("create temp lease: %w", err)
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(append(b, '\n')); err != nil {
		tmp.Close()
		return Lease{}, fmt.Errorf("write lease: %w", err)
	}
	if err := tmp.Close(); err != nil {
		return Lease{}, fmt.Errorf("close temp lease: %w", err)
	}
	if err := os.Rename(tmp.Name(), s.LeasePath(l.Tracker, l.TaskID)); err != nil {
		return Lease{}, fmt.Errorf("install lease: %w", err)
	}
	return l, nil
}

// GetLease returns the active local lease for (tracker, taskID), if present.
func (s *StateDir) GetLease(tracker, taskID string) (Lease, bool, error) {
	b, err := os.ReadFile(s.LeasePath(tracker, taskID))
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
	if err := os.MkdirAll(s.LeasesDir(), 0o755); err != nil {
		return false, fmt.Errorf("create leases dir: %w", err)
	}
	unlock, err := s.lockLease(tracker, taskID)
	if err != nil {
		return false, err
	}
	defer unlock()
	err = os.Remove(s.LeasePath(tracker, taskID))
	if errors.Is(err, os.ErrNotExist) {
		return false, nil
	}
	if err != nil {
		return false, fmt.Errorf("remove lease: %w", err)
	}
	return true, nil
}

func (s *StateDir) lockLease(tracker, taskID string) (func(), error) {
	lockPath := s.LeasePath(tracker, taskID) + ".lock"
	deadline := time.Now().Add(5 * time.Second)
	for {
		l, _, err := flock(lockPath)
		if err == nil {
			return func() { _ = l.Release() }, nil
		}
		if !errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("lock lease %s/%s: %w", tracker, taskID, err)
		}
		if time.Now().After(deadline) {
			return nil, fmt.Errorf("lock lease %s/%s: timed out", tracker, taskID)
		}
		time.Sleep(10 * time.Millisecond)
	}
}

// IsTaskLeased reports whether (tracker, taskID) currently holds a local human lease.
func (s *StateDir) IsTaskLeased(tracker, taskID string) bool {
	_, err := os.Stat(s.LeasePath(tracker, taskID))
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
