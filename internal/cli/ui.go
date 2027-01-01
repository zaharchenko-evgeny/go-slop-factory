package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"net/http"
	"os/signal"
	"path/filepath"
	"syscall"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/ui"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

func (a *App) cmdUI(ctx context.Context, dir, surfaceOverride string, args []string) error {
	fs := flag.NewFlagSet("ui", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	addr := fs.String("addr", "127.0.0.1:8765", "HTTP listen address")
	all := fs.Bool("all", false, "include all factories with state on this machine")
	exportDir := fs.String("export", "", "export a static snapshot to dir and exit")
	if err := fs.Parse(args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	def, err := plugins.LoadDefinition(a.Reg, dir)
	if err != nil {
		return err
	}
	if *exportDir == "" {
		if surf, _, err := a.resolveSurface(def, surfaceOverride); err == nil {
			if remote, ok := surf.(runtimekit.RemoteUISurface); ok {
				sigCtx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
				defer stop()
				if served, err := remote.ServeUI(sigCtx, def, *addr, a.Stdout); served || err != nil {
					return err
				}
			}
		}
	}
	cw, err := core.Compile(def, a.Reg)
	if err != nil {
		return err
	}
	eng, err := core.NewEngine(cw, a.Reg, core.EngineOptions{})
	if err != nil {
		return err
	}
	defer eng.Close()
	opts := ui.Options{Engine: eng}
	if sd, err := statekit.NewStateDir(def.Factory.Name); err == nil {
		opts.StateDir = sd
		if j, err := a.openJournal(def, sd); err == nil {
			defer j.Close()
			opts.Journal = j
		}
	}
	if *all {
		if base, err := statekit.BaseDir(); err == nil {
			opts.FactoriesBaseDir = base
			opts.JournalOpener = func(name string) (ui.RunJournal, error) {
				return a.openJournal(def, statekit.NewStateDirAt(filepath.Join(base, name), name))
			}
		}
	}
	srv := ui.NewServer(opts)
	if *exportDir != "" {
		if err := srv.Export(ctx, *exportDir); err != nil {
			return err
		}
		fmt.Fprintf(a.Stdout, "exported snapshot to %s\n", *exportDir)
		return nil
	}
	httpSrv := &http.Server{Addr: *addr, Handler: srv.Handler()}
	go func() {
		<-ctx.Done()
		_ = httpSrv.Close()
	}()
	fmt.Fprintf(a.Stdout, "serving progress UI at http://%s\n", *addr)
	if err := httpSrv.ListenAndServe(); err != nil && !errors.Is(err, http.ErrServerClosed) {
		return err
	}
	return nil
}
