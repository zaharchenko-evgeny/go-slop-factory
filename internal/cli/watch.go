package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"io/fs"
	"os"
	"os/signal"
	"path/filepath"
	"regexp"
	"strings"
	"syscall"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/internal/state"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/ui"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

const (
	// watchTimeout is how long a watch runs unless --timeout says otherwise.
	watchTimeout = 10 * time.Minute
	// watchLookTimeout bounds one look at all factories, so that one that hangs shows up as an error.
	watchLookTimeout = 2 * time.Minute
	// watchLookGrace is for a factory that does not stop when its time is over.
	watchLookGrace = 10 * time.Second
)

var cursorName = regexp.MustCompile(`^[A-Za-z0-9_-]+$`)

// cmdWatch reports what changes in the registered factories, one line for each event. What it printed is
// kept in a cursor file, so the next watch goes on from there.
func (a *App) cmdWatch(ctx context.Context, c invocation) error {
	fs := flag.NewFlagSet("watch", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	var only stringSliceFlag
	fs.Var(&only, "only", "watch only these registered factories (repeatable or comma-separated)")
	interval := fs.Duration("interval", 15*time.Second, "time between two looks")
	timeout := fs.Duration("timeout", watchTimeout, "stop after this time, once the look under way is done (0 never stops)")
	once := fs.Bool("once", false, "stop after the first look that has something to report")
	attention := fs.Bool("attention", false, "report only what a person should hear about at once")
	cursor := fs.String("cursor", "default", "name of the saved position; give each watcher its own")
	if err := parseFlagsFlexible(fs, c.args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	switch {
	case fs.NArg() > 0:
		return &ExitError{Code: 2, Err: fmt.Errorf("unexpected watch argument %q", fs.Arg(0))}
	case *interval < time.Second:
		return &ExitError{Code: 2, Err: errors.New("--interval must be at least 1s")}
	case *timeout < 0:
		return &ExitError{Code: 2, Err: errors.New("--timeout must not be negative")}
	case !cursorName.MatchString(*cursor):
		return &ExitError{Code: 2, Err: errors.New("--cursor takes letters, digits, - and _")}
	}
	base, err := statekit.BaseDir()
	if err != nil {
		return err
	}
	if err := os.MkdirAll(base, 0o755); err != nil {
		return fmt.Errorf("create state directory: %w", err)
	}
	path := filepath.Join(base, "watch-"+*cursor+".json")
	lock, err := statekit.LockFile(strings.TrimSuffix(path, ".json") + ".lock")
	if err != nil {
		return fmt.Errorf("another watch uses the cursor %q: %w", *cursor, err)
	}
	defer lock.Release()
	pos, err := loadWatchCursor(path)
	if err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	var deadline <-chan time.Time
	if *timeout > 0 {
		deadline = time.After(*timeout)
	}
	for {
		var events []ui.WatchEvent
		events, pos, err = a.watchLook(ctx, c, only, pos)
		if ctx.Err() != nil {
			return nil
		}
		if err != nil {
			return err
		}
		printed, err := a.printWatchEvents(events, *attention, c.json)
		if err != nil {
			return err
		}
		// Saved after the output: a crash in between repeats events and loses none.
		if err := state.WriteJSON(path, pos); err != nil {
			return fmt.Errorf("save watch cursor: %w", err)
		}
		if *once && printed > 0 {
			return nil
		}
		select {
		case <-ctx.Done():
			return nil
		case <-deadline:
			fmt.Fprintf(a.Stderr, "watch stopped after %s; the next one with the same cursor goes on from here\n", *timeout)
			return nil
		case <-time.After(*interval):
		}
	}
}

// printWatchEvents writes the events and returns how many it wrote.
func (a *App) printWatchEvents(events []ui.WatchEvent, attention, jsonOut bool) (int, error) {
	printed := 0
	for _, e := range events {
		if attention && !e.NeedsAttention() {
			continue
		}
		if err := writeWatchEvent(a.Stdout, e, jsonOut); err != nil {
			return printed, err
		}
		printed++
	}
	return printed, nil
}

func loadWatchCursor(path string) (ui.WatchCursor, error) {
	var pos ui.WatchCursor
	b, err := os.ReadFile(path)
	if errors.Is(err, fs.ErrNotExist) {
		return pos, nil
	}
	if err != nil {
		return pos, err
	}
	if err := json.Unmarshal(b, &pos); err != nil {
		return pos, fmt.Errorf("parse watch cursor %s (delete it to start over): %w", path, err)
	}
	return pos, nil
}

// watchLook is watchOnce that returns also when a factory hangs and does not stop when it is told to.
func (a *App) watchLook(ctx context.Context, c invocation, only []string, pos ui.WatchCursor) ([]ui.WatchEvent, ui.WatchCursor, error) {
	type look struct {
		events []ui.WatchEvent
		pos    ui.WatchCursor
		err    error
	}
	done := make(chan look, 1)
	go func() {
		var l look
		l.events, l.pos, l.err = a.watchOnce(ctx, c, only, pos)
		done <- l
	}()
	select {
	case l := <-done:
		return l.events, l.pos, l.err
	case <-ctx.Done():
		return nil, pos, ctx.Err()
	case <-time.After(watchLookTimeout + watchLookGrace):
		return nil, pos, fmt.Errorf("a factory did not answer for %s; find it with `factory overview --only <name>`", watchLookTimeout+watchLookGrace)
	}
}

// watchOnce looks at the chosen factories and returns what changed since pos.
func (a *App) watchOnce(ctx context.Context, c invocation, only []string, pos ui.WatchCursor) ([]ui.WatchEvent, ui.WatchCursor, error) {
	records, err := a.overviewRecords(c.dir, c.factory, only)
	if err != nil {
		return nil, pos, err
	}
	ctx, cancel := context.WithTimeout(ctx, watchLookTimeout)
	defer cancel()
	ov := ui.CollectOverview(ctx, func() time.Time { return time.Now().UTC() }, a.overviewInputs(records, c.surface))
	changes, next := ui.DiffOverview(pos, ov)
	events := make([]ui.WatchEvent, 0, len(changes))
	for _, e := range changes {
		news := true
		if e.Kind == ui.EventTaskLeft {
			detail, final, err := a.loadTaskDetail(ctx, e.Dir, c.surface, e.Task.Tracker, e.Task.ID)
			e, news = ui.ResolveLeft(e, detail, final, err)
		}
		if news {
			events = append(events, e)
		}
	}
	return events, next, nil
}

// loadTaskDetail reads one task where the state of its factory lives, and the final stages of the factory.
func (a *App) loadTaskDetail(ctx context.Context, dir, surfaceOverride, tracker, id string) (detail ui.TaskDetail, final []string, err error) {
	def, err := a.loadRunning(dir)
	if err != nil {
		return detail, nil, err
	}
	final = def.Workflow.Stages.Final
	surf, _, err := a.resolveSurface(def, surfaceOverride)
	if err != nil {
		return detail, final, err
	}
	if remote, ok := surf.(runtimekit.RemoteSurface); ok {
		if handled, err := forwardJSON(ctx, def, remote, &detail, "task", "show", id, "--tracker", tracker); handled {
			return detail, final, err
		}
	}
	f, err := a.openFactory(ctx, dir, surfaceOverride)
	if err != nil {
		return detail, final, err
	}
	defer f.Close(ctx)
	detail, err = f.Reader().TaskDetail(ctx, tracker, id)
	return detail, final, err
}

func writeWatchEvent(w io.Writer, e ui.WatchEvent, jsonOut bool) error {
	if jsonOut {
		return json.NewEncoder(w).Encode(e) // one line for each event
	}
	parts := []string{e.At.Local().Format(time.DateTime), e.Factory, e.Kind}
	if e.Task != nil {
		stage := e.Task.Stage
		if e.From != "" && e.From != stage {
			stage = e.From + " -> " + stage
		}
		parts = append(parts, e.Task.Tracker+":"+e.Task.ID, "["+stage+"]", e.Task.Title)
		if e.Kind == ui.EventNeedsPerson {
			for _, wait := range e.Task.WaitingOn {
				if wait.Who == ui.WaitPerson {
					parts = append(parts, "| "+waitLine(wait))
				}
			}
		}
	}
	if e.Error != "" {
		parts = append(parts, e.Error)
	}
	_, err := fmt.Fprintln(w, strings.Join(parts, " "))
	return err
}
