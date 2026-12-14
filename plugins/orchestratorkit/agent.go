package orchestratorkit

import (
	"os"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

var _ runtimekit.RuntimeSurface = (*Runtime)(nil)

// Isolation reports the isolation tier enforced by the surface's configured (or default) executor.
func (s *Runtime) Isolation(def core.Definition) (string, error) {
	ex, _, err := s.newExecutor(def)
	if err != nil {
		return "", err
	}
	return ex.Caps().Isolation, nil
}

// RunsHarness reports whether the hosting surface can run agent: every registered harness.
func (s *Runtime) RunsHarness(agent runtimekit.Agent) bool { return agent != nil }

// shortcut: caps full-log usage scans at 64 MiB; upgrade to streaming line parsing if single runs exceed that.
const maxUsageLogBytes = 64 << 20

// parseRunUsage extracts usage from out, preferring output.log when the executor truncated
// its in-memory stdout/stderr capture (such as worktree's 1 MiB LimitedBuffer).
func (d *driver) parseRunUsage(harness runtimekit.Agent, runID core.RunID, out runtimekit.RunOutput) (core.RunUsage, bool) {
	parser, ok := harness.(runtimekit.UsageParser)
	if !ok {
		return core.RunUsage{}, false
	}
	if !out.Usage.IsZero() {
		return out.Usage, true
	}
	if d.sd != nil && runID != "" {
		logPath := common.LogPath(d.sd.Root(), runID)
		if info, err := os.Stat(logPath); err == nil && info.Size() > int64(len(out.Stdout)+len(out.Stderr)) && info.Size() <= maxUsageLogBytes {
			if data, err := os.ReadFile(logPath); err == nil {
				logOut := out
				logOut.Stdout = string(data)
				logOut.Stderr = ""
				if parsed, ok := parser.ParseUsage(logOut); ok {
					return parsed, true
				}
			}
		}
	}
	return parser.ParseUsage(out)
}
