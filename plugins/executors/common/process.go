package common

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"syscall"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

var ErrAgentProcessActive = errors.New("previous agent process still holds its lock")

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
