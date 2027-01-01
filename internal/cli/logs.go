package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

const logFollowInterval = 250 * time.Millisecond

// cmdLogs prints one agent run's output.log or the daemon log from the state dir.
func (a *App) cmdLogs(ctx context.Context, dir string, args []string) error {
	fs := flag.NewFlagSet("logs", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	runID := fs.String("run", "", "agent run ID whose output.log to print")
	daemon := fs.Bool("daemon", false, "print the daemon log")
	follow := fs.Bool("follow", false, "keep printing new output until interrupted")
	usage := errors.New("usage: factory logs (--run <run_id> | --daemon) [--follow]")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	if fs.NArg() > 0 || (*runID == "") == !*daemon {
		return &ExitError{Code: 2, Err: usage}
	}
	if *runID != "" && (strings.ContainsAny(*runID, `/\`) || *runID == "." || *runID == "..") {
		return &ExitError{Code: 2, Err: fmt.Errorf("invalid run id %q", *runID)}
	}
	def, err := plugins.LoadDefinition(a.Reg, dir)
	if err != nil {
		return err
	}
	sd, err := statekit.NewStateDir(def.Factory.Name)
	if err != nil {
		return err
	}
	path := filepath.Join(sd.LogsDir(), "daemon.log")
	what := "daemon log"
	if *runID != "" {
		path = filepath.Join(sd.LogsDir(), *runID, "output.log")
		what = "log of run " + *runID
	}
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return fmt.Errorf("no %s at %s (is the factory %q started, and is the run ID right?)", what, path, def.Factory.Name)
	}
	if err != nil {
		return fmt.Errorf("open %s: %w", what, err)
	}
	defer f.Close()
	return copyLog(ctx, a.Stdout, f, *follow)
}

// copyLog writes f to w, and with follow keeps polling for appended bytes until ctx ends.
func copyLog(ctx context.Context, w io.Writer, f *os.File, follow bool) error {
	for {
		if _, err := io.Copy(w, f); err != nil {
			return fmt.Errorf("read log: %w", err)
		}
		if !follow {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-time.After(logFollowInterval):
		}
		// A log truncated under us restarts from the top.
		if st, err := f.Stat(); err == nil {
			if pos, err := f.Seek(0, io.SeekCurrent); err == nil && st.Size() < pos {
				if _, err := f.Seek(0, io.SeekStart); err != nil {
					return fmt.Errorf("rewind log: %w", err)
				}
			}
		}
	}
}
