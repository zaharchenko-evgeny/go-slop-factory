// Package statekit manages the out-of-checkout state directory of one factory:
// owner marker, daemon lock, halt sentinel, human leases, and per-run directories.
package statekit

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"sort"
	"strconv"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// DefaultJournalFile is the default SQLite journal filename inside a StateDir.
const DefaultJournalFile = "journal.sqlite"

// OwnerID identifies who may use a factory's state directory: the git origin URL
// of the definition directory (stable across checkouts), else the directory path.
func OwnerID(defDir string) string {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "git", "-C", defDir, "remote", "get-url", "origin")
	if out, err := cmd.Output(); err == nil {
		if u := strings.TrimSpace(string(out)); u != "" {
			return u
		}
	}
	return defDir
}

// BaseDir returns the directory holding all factory state directories.
func BaseDir() (string, error) {
	if v := os.Getenv("FACTORY_STATE"); v != "" {
		return v, nil
	}
	if v := os.Getenv("XDG_STATE_HOME"); v != "" {
		return filepath.Join(v, "factory"), nil
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return "", fmt.Errorf("resolve state dir: %w", err)
	}
	return filepath.Join(home, ".local", "state", "factory"), nil
}

// StateDir is the state directory of one named factory.
type StateDir struct {
	root string
	name string
}

// NewStateDir resolves the state directory for factory name from the environment.
func NewStateDir(name string) (*StateDir, error) {
	if name == "" || strings.ContainsAny(name, `/\`) || name == "." || name == ".." {
		return nil, fmt.Errorf("invalid factory name %q", name)
	}
	base, err := BaseDir()
	if err != nil {
		return nil, err
	}
	return &StateDir{root: filepath.Join(base, name), name: name}, nil
}

// NewStateDirAt builds a StateDir at an explicit root (used by tools and tests).
func NewStateDirAt(root, name string) *StateDir { return &StateDir{root: root, name: name} }

func (s *StateDir) Name() string { return s.name }
func (s *StateDir) Root() string { return s.root }
func (s *StateDir) File(elem ...string) string {
	parts := make([]string, 0, 1+len(elem))
	parts = append(parts, s.root)
	parts = append(parts, elem...)
	return filepath.Join(parts...)
}
func (s *StateDir) OwnerPath() string      { return filepath.Join(s.root, "owner") }
func (s *StateDir) LockPath() string       { return filepath.Join(s.root, "lock") }
func (s *StateDir) MirrorsDir() string     { return filepath.Join(s.root, "mirrors") }
func (s *StateDir) SkillsCacheDir() string { return filepath.Join(s.root, "skills-cache") }
func (s *StateDir) ToolsDir() string       { return filepath.Join(s.root, "tools") }
func (s *StateDir) LogsDir() string        { return filepath.Join(s.root, "logs") }
func (s *StateDir) DefinitionsDir() string { return filepath.Join(s.root, "definitions") }
func (s *StateDir) HaltPath() string       { return filepath.Join(s.root, "halt.json") }

// WriteHalt atomically persists the kill-switch marker via temp file and rename.
func (s *StateDir) WriteHalt(st core.HaltState) error {
	if err := os.MkdirAll(s.root, 0o755); err != nil {
		return err
	}
	st.Halted = true
	if st.At.IsZero() {
		st.At = time.Now().UTC()
	}
	data, err := json.MarshalIndent(st, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(s.root, "halt-*.tmp")
	if err != nil {
		return err
	}
	tmpName := tmp.Name()
	if _, err := tmp.Write(append(data, '\n')); err != nil {
		tmp.Close()
		os.Remove(tmpName)
		return err
	}
	if err := tmp.Close(); err != nil {
		os.Remove(tmpName)
		return err
	}
	if err := os.Rename(tmpName, s.HaltPath()); err != nil {
		os.Remove(tmpName)
		return err
	}
	return nil
}

// ClearHalt removes the kill-switch marker. Calling it when not halted succeeds.
func (s *StateDir) ClearHalt() error {
	if err := os.Remove(s.HaltPath()); err != nil && !errors.Is(err, os.ErrNotExist) {
		return err
	}
	return nil
}

// ReadHalt reads the kill-switch marker. A missing file means not halted; a corrupt file returns an error.
func (s *StateDir) ReadHalt() (core.HaltState, error) {
	raw, err := os.ReadFile(s.HaltPath())
	if errors.Is(err, os.ErrNotExist) {
		return core.HaltState{}, nil
	}
	if err != nil {
		return core.HaltState{}, err
	}
	var st core.HaltState
	if err := json.Unmarshal(raw, &st); err != nil {
		return core.HaltState{}, fmt.Errorf("parse %s: %w", s.HaltPath(), err)
	}
	return st, nil
}

func (s *StateDir) runsDir() string { return filepath.Join(s.root, "runs") }

func (s *StateDir) RunDir(runID string) string       { return filepath.Join(s.runsDir(), runID) }
func (s *StateDir) RunSkillsDir(runID string) string { return filepath.Join(s.RunDir(runID), "skills") }
func (s *StateDir) RunConfigDir(runID string) string { return filepath.Join(s.RunDir(runID), "config") }

// WorktreeRoot returns override if set, otherwise <root>/worktrees.
func (s *StateDir) WorktreeRoot(override string) string {
	if override != "" {
		return override
	}
	return filepath.Join(s.root, "worktrees")
}

// Init creates the directory layout and claims the state directory for ownerID
// (the location of the factory definition). A different existing owner is an error.
func (s *StateDir) Init(ownerID string) error {
	if ownerID == "" {
		return errors.New("owner id must not be empty")
	}
	for _, d := range []string{s.root, s.MirrorsDir(), s.SkillsCacheDir(), s.ToolsDir(), s.LogsDir(), s.runsDir()} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			return err
		}
	}
	existing, err := os.ReadFile(s.OwnerPath())
	if err == nil {
		return s.checkOwner(strings.TrimSpace(string(existing)), ownerID)
	}
	if !errors.Is(err, os.ErrNotExist) {
		return err
	}
	// Write atomically; link() fails if a concurrent Init created owner first.
	tmp, err := os.CreateTemp(s.root, "owner-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.WriteString(ownerID + "\n"); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	if err := os.Link(tmp.Name(), s.OwnerPath()); err != nil {
		if errors.Is(err, os.ErrExist) {
			existing, rerr := os.ReadFile(s.OwnerPath())
			if rerr != nil {
				return rerr
			}
			return s.checkOwner(strings.TrimSpace(string(existing)), ownerID)
		}
		return err
	}
	return nil
}

func (s *StateDir) checkOwner(existing, requested string) error {
	if existing == requested {
		return nil
	}
	return fmt.Errorf("state directory %s is owned by %q; requested owner %q differs (pick another factory name or remove %s)",
		s.root, existing, requested, s.OwnerPath())
}

// ReadOwner returns the recorded owner.
func (s *StateDir) ReadOwner() (string, error) {
	b, err := os.ReadFile(s.OwnerPath())
	return strings.TrimSpace(string(b)), err
}

// Lock is an exclusive daemon lock on the state directory.
type Lock struct {
	mu sync.Mutex
	f  *os.File
}

// ErrLocked is returned when another process holds the lock.
var ErrLocked = errors.New("state directory is locked by another process")

// ErrTaskLocked is returned when another driver holds a task's lock.
var ErrTaskLocked = errors.New("task is being driven by another process")

// AcquireLock takes the exclusive flock and records the current PID in it.
func (s *StateDir) AcquireLock() (*Lock, error) { return LockFile(s.LockPath()) }

// LockFile takes the exclusive flock on path and records the current PID in it. It fails at once with
// ErrLocked while another process holds it.
func LockFile(path string) (*Lock, error) {
	l, pid, err := flock(path)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		if pid > 0 {
			return nil, fmt.Errorf("%w (pid %d)", ErrLocked, pid)
		}
		return nil, ErrLocked
	}
	return l, err
}

// TaskLockPath is the flock file held by whoever drives (tracker, taskID).
func (s *StateDir) TaskLockPath(tracker, taskID string) string {
	return filepath.Join(s.root, "task-locks", strings.TrimSuffix(leaseFileName(tracker, taskID), ".json")+".lock")
}

// AcquireTaskLock takes the exclusive right to drive (tracker, taskID); it fails at once with
// ErrTaskLocked, naming the holder's PID, while another driver (in any process) holds it.
func (s *StateDir) AcquireTaskLock(tracker, taskID string) (*Lock, error) {
	p := s.TaskLockPath(tracker, taskID)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return nil, err
	}
	l, pid, err := flock(p)
	if errors.Is(err, syscall.EWOULDBLOCK) {
		return nil, fmt.Errorf("%w: %s/%s is held by pid %d (%s)", ErrTaskLocked, tracker, taskID, pid, p)
	}
	return l, err
}

// flock takes a non-blocking exclusive flock on path and records the current PID in it.
// When the lock is held it returns EWOULDBLOCK and the holder's PID (0 when unreadable).
func flock(path string) (*Lock, int, error) {
	f, err := os.OpenFile(path, os.O_RDWR|os.O_CREATE, 0o644)
	if err != nil {
		return nil, 0, err
	}
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		f.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			pid, _ := readPID(path)
			return nil, pid, syscall.EWOULDBLOCK
		}
		return nil, 0, err
	}
	if err := f.Truncate(0); err != nil {
		f.Close()
		return nil, 0, err
	}
	if _, err := f.WriteAt([]byte(strconv.Itoa(os.Getpid())+"\n"), 0); err != nil {
		f.Close()
		return nil, 0, err
	}
	return &Lock{f: f}, 0, nil
}

// Release clears the PID and drops the lock. Safe to call twice or concurrently.
func (l *Lock) Release() error {
	if l == nil {
		return nil
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.f == nil {
		return nil
	}
	f := l.f
	l.f = nil
	_ = f.Truncate(0)
	err := syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("release lock: %w", err)
	}
	return nil
}

// ReadLockPID returns the PID of the live lock holder; ok is false when no process holds the lock.
func (s *StateDir) ReadLockPID() (int, bool) {
	f, err := os.OpenFile(s.LockPath(), os.O_RDWR, 0)
	if err != nil {
		return 0, false
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err == nil {
		_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
		return 0, false // nobody holds it
	}
	return readPID(s.LockPath())
}

// readPID reads the PID a lock holder recorded in path.
func readPID(path string) (int, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return 0, false
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(b)))
	if err != nil || pid <= 0 {
		return 0, false
	}
	return pid, true
}

// ListLockedTaskIDs returns the lowercased task IDs (the suffix after "--" in task-locks)
// whose task lock file names a live holder PID (without taking LOCK_EX).
func (s *StateDir) ListLockedTaskIDs() ([]string, error) {
	dir := filepath.Join(s.root, "task-locks")
	entries, err := os.ReadDir(dir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("read task-locks dir: %w", err)
	}
	var locked []string
	for _, e := range entries {
		if e.IsDir() || !strings.HasSuffix(e.Name(), ".lock") {
			continue
		}
		p := filepath.Join(dir, e.Name())
		raw, err := os.ReadFile(p)
		if errors.Is(err, os.ErrNotExist) {
			continue
		}
		if err != nil {
			return nil, fmt.Errorf("read task lock %s: %w", e.Name(), err)
		}
		pid, err := strconv.Atoi(strings.TrimSpace(string(raw)))
		if err != nil || pid <= 0 {
			continue
		}
		if kerr := syscall.Kill(pid, 0); kerr != nil && !errors.Is(kerr, syscall.EPERM) {
			continue
		}
		stem := strings.TrimSuffix(e.Name(), ".lock")
		if _, taskID, ok := strings.Cut(stem, "--"); ok && taskID != "" {
			locked = append(locked, taskID)
		}
	}
	sort.Strings(locked)
	return locked, nil
}

// ListFactories returns the names of initialised factories under baseDir, sorted.
func ListFactories(baseDir string) ([]string, error) {
	entries, err := os.ReadDir(baseDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var names []string
	for _, e := range entries {
		if !e.IsDir() {
			continue
		}
		if _, err := os.Stat(filepath.Join(baseDir, e.Name(), "owner")); err == nil {
			names = append(names, e.Name())
		}
	}
	sort.Strings(names)
	return names, nil
}
