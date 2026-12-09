package common

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

var ErrAgentProcessActive = errors.New("previous agent process still holds its lock")

// AgentPIDPath returns the path holding the recorded child PGID/PID for a running agent.
func AgentPIDPath(stateDir string, id core.RunID) string {
	return filepath.Join(filepath.Dir(LogPath(stateDir, id)), "agent.pid")
}

// WriteAgentPID persists pid so Stop can terminate orphaned process groups after a daemon restart.
func WriteAgentPID(stateDir string, id core.RunID, pid int) error {
	if stateDir == "" || pid <= 0 {
		return nil
	}
	p := AgentPIDPath(stateDir, id)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return fmt.Errorf("create agent pid dir: %w", err)
	}
	if err := os.WriteFile(p, []byte(strconv.Itoa(pid)+"\n"), 0o600); err != nil {
		return fmt.Errorf("write agent pid: %w", err)
	}
	return nil
}

// StopAgentProcess sends SIGTERM then SIGKILL to the recorded process group of id if alive, and removes the pid file.
func StopAgentProcess(ctx context.Context, stateDir string, id core.RunID) error {
	if stateDir == "" {
		return nil
	}
	p := AgentPIDPath(stateDir, id)
	data, err := os.ReadFile(p)
	if errors.Is(err, os.ErrNotExist) {
		return nil
	}
	if err != nil {
		return fmt.Errorf("read agent pid: %w", err)
	}
	pid, err := strconv.Atoi(strings.TrimSpace(string(data)))
	if err != nil || pid <= 0 {
		_ = os.Remove(p)
		return nil
	}
	if err := syscall.Kill(-pid, syscall.SIGTERM); err == nil {
		deadline := time.Now().Add(3 * time.Second)
		for time.Now().Before(deadline) {
			if err := syscall.Kill(-pid, 0); errors.Is(err, syscall.ESRCH) {
				break
			}
			select {
			case <-ctx.Done():
				return ctx.Err()
			case <-time.After(50 * time.Millisecond):
			}
		}
		_ = syscall.Kill(-pid, syscall.SIGKILL)
	}
	_ = os.Remove(p)
	return nil
}

// LockAgentProcess uses the lifetime of an inherited descriptor to guard a run across
// daemon restarts. Callers must close their descriptor without explicitly unlocking it.
func LockAgentProcess(ctx context.Context, stateDir string, id core.RunID) (*os.File, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	dir := filepath.Dir(LogPath(stateDir, id))
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return nil, fmt.Errorf("create agent lock directory: %w", err)
	}
	file, err := os.OpenFile(filepath.Join(dir, "agent.lock"), os.O_CREATE|os.O_RDWR, 0o600)
	if err != nil {
		return nil, fmt.Errorf("open agent lock: %w", err)
	}
	if err := syscall.Flock(int(file.Fd()), syscall.LOCK_EX|syscall.LOCK_NB); err != nil {
		file.Close()
		if errors.Is(err, syscall.EWOULDBLOCK) {
			return nil, fmt.Errorf("run %s: %w", id, ErrAgentProcessActive)
		}
		return nil, fmt.Errorf("lock agent process: %w", err)
	}
	return file, nil
}
