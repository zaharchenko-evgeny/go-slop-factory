package local

import (
	"context"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"syscall"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

// executablePath resolves the binary re-run as the background daemon.
var executablePath = os.Executable

// daemonStartTimeout bounds how long Start waits for the background daemon to take the lock.
const daemonStartTimeout = 5 * time.Second

// Start runs the poll + reconcile loop in this process when opts.Foreground is set. Otherwise it
// starts that loop in a detached `start --foreground` process and returns once the process holds
// the state lock; a running daemon makes Start a no-op.
func (s *Surface) Start(ctx context.Context, def core.Definition, opts core.StartOpts) error {
	if opts.Foreground {
		return s.Serve(ctx, def, opts)
	}
	if _, err := s.Validate(def); err != nil {
		return err
	}
	sd, err := s.StateDir(def)
	if err != nil {
		return err
	}
	if err := sd.Init(statekit.OwnerID(def.HomeDir())); err != nil {
		return err
	}
	return s.startDaemon(ctx, def, sd)
}

// Stop asks the running factory to exit: SIGTERM, or SIGKILL when now is set.
func (s *Surface) Stop(ctx context.Context, def core.Definition, now bool) error {
	return s.StopLoop(ctx, def, now)
}

// startDaemon spawns `<exe> -C <dir> --surface <name> start --foreground` in its own session,
// logging to <state>/logs/daemon.log, and waits until it holds the state lock.
func (s *Surface) startDaemon(ctx context.Context, def core.Definition, sd *statekit.StateDir) error {
	if _, running := sd.ReadLockPID(); running {
		return nil
	}
	exe, err := executablePath()
	if err != nil {
		return fmt.Errorf("resolve factory executable: %w", err)
	}
	logPath := filepath.Join(sd.LogsDir(), "daemon.log")
	logFile, err := os.OpenFile(logPath, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
	if err != nil {
		return err
	}
	defer logFile.Close()
	cmd := exec.Command(exe, "-C", def.HomeDir(), "--surface", s.name, "start", "--foreground")
	cmd.Stdout, cmd.Stderr = logFile, logFile
	cmd.SysProcAttr = &syscall.SysProcAttr{Setsid: true}
	if err := cmd.Start(); err != nil {
		return fmt.Errorf("start daemon: %w", err)
	}
	exited := make(chan error, 1)
	go func() { exited <- cmd.Wait() }() // reaps the child whenever it exits
	deadline := time.NewTimer(daemonStartTimeout)
	defer deadline.Stop()
	tick := time.NewTicker(50 * time.Millisecond)
	defer tick.Stop()
	for {
		if _, running := sd.ReadLockPID(); running {
			return nil
		}
		select {
		case err := <-exited:
			if _, running := sd.ReadLockPID(); running {
				return nil // another daemon won the lock race
			}
			return fmt.Errorf("daemon exited before taking the lock (%v); %s:\n%s", err, logPath, logTail(logPath))
		case <-deadline.C:
			return fmt.Errorf("daemon pid %d did not take the lock within %s; %s:\n%s", cmd.Process.Pid, daemonStartTimeout, logPath, logTail(logPath))
		case <-ctx.Done():
			return ctx.Err()
		case <-tick.C:
		}
	}
}

// logTail returns the last 20 lines of the file at path.
func logTail(path string) string {
	b, err := os.ReadFile(path)
	if err != nil {
		return err.Error()
	}
	lines := strings.Split(strings.TrimRight(string(b), "\n"), "\n")
	if len(lines) > 20 {
		lines = lines[len(lines)-20:]
	}
	return strings.Join(lines, "\n")
}
