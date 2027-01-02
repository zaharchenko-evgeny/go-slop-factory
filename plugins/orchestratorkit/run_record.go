package orchestratorkit

import (
	"context"
	"errors"
	"io/fs"
	"os"
	"path/filepath"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// writePrompt writes the prompt file the harness of a run reads, and keeps a copy beside the run's
// output.log for `factory trace`. The copy explains the run and decides nothing, so its failure is only logged.
func (d *driver) writePrompt(ws runtimekit.Workspace, prompt string) (string, error) {
	kept := filepath.Join(filepath.Dir(common.LogPath(d.sd.Root(), ws.RunID)), runtimekit.RunPromptFile)
	err := os.MkdirAll(filepath.Dir(kept), 0o755)
	if err == nil {
		err = os.WriteFile(kept, []byte(prompt), 0o600)
	}
	if err != nil {
		d.s.logf("run %s: keep its prompt: %v", ws.RunID, err)
	}
	file := filepath.Join(ws.ConfigDir, "prompt.md")
	return file, os.WriteFile(file, []byte(prompt), 0o644)
}

// collect waits for the agent of a run and returns its output and the outcome it reported, if any.
func (d *driver) collect(ctx context.Context, ws runtimekit.Workspace) (runtimekit.RunOutput, *runtimekit.RunReport, error) {
	out, err := d.ex.Collect(ctx, ws)
	return out, d.keepReports(ws), err
}

// keepReports stores what the agent reported in its run beside output.log, before the config dir goes
// with the run, and returns the outcome the agent ended the step with.
func (d *driver) keepReports(ws runtimekit.Workspace) *runtimekit.RunReport {
	src := filepath.Join(ws.ConfigDir, runtimekit.RunReportsFile)
	data, err := os.ReadFile(src)
	if errors.Is(err, fs.ErrNotExist) || err == nil && len(data) == 0 {
		return nil
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(filepath.Dir(common.LogPath(d.sd.Root(), ws.RunID)), runtimekit.RunReportsFile), data, 0o600)
	}
	if err != nil {
		d.s.logf("run %s: keep its reports: %v", ws.RunID, err)
	}
	reports, err := runtimekit.ReadRunReports(src)
	if err != nil {
		d.s.logf("run %s: %v", ws.RunID, err)
	}
	last, ok := runtimekit.LastOutcome(reports)
	if !ok {
		return nil
	}
	return &last
}
