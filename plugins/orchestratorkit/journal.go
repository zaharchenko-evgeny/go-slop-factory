package orchestratorkit

import (
	"context"
	"fmt"
	"io"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

func (s *Runtime) OpenRunStats(ctx context.Context, cw *core.CompiledWorkflow, journal core.DeliveryJournal) (core.RunStatsProvider, io.Closer, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	if s.cfg.RunStats == "" {
		if !cw.NeedsRunStats() {
			return nil, nil, nil
		}
		stats, _ := journal.(core.RunStatsProvider)
		return stats, nil, nil
	}
	sd, err := s.StateDir(cw.Definition)
	if err != nil {
		return nil, nil, err
	}
	stats, err := s.reg.NewRunStats(s.cfg.RunStats, core.RunStatsConfig{Path: sd.File(statekit.DefaultJournalFile), Extra: s.cfg.Extra})
	if err != nil {
		return nil, nil, err
	}
	closer, _ := stats.(io.Closer)
	return stats, closer, nil
}

// defaultJournal is the journal plugin used when the surface config does not name one.
const defaultJournal = "sqlite"

// DefaultJournal returns the default durable journal plugin name for hosting surfaces.
func (s *Runtime) DefaultJournal() string { return defaultJournal }

// OpenJournal opens the journal plugin the surface is configured with. A journal that is not
// durable, such as "none", gets in-memory runs: the tracker holds the task state and the delivery
// guarantee does not hold. A durable journal must keep its runs, so a replayed run.start finds them.
func (s *Runtime) OpenJournal(sd *statekit.StateDir) (Journal, error) {
	kind := s.cfg.Journal
	if kind == "" {
		kind = defaultJournal
	}
	j, err := s.reg.NewJournal(kind, core.JournalConfig{Path: sd.File(statekit.DefaultJournalFile), Extra: s.cfg.Extra})
	if err != nil {
		return nil, err
	}
	if lj, ok := j.(Journal); ok {
		return lj, nil
	}
	if j.Durable() {
		_ = j.Close()
		return nil, fmt.Errorf("surface %q: durable journal %q keeps no runs or run completions, which this surface needs; use journal %q", s.name, kind, defaultJournal)
	}
	return newMemRuns(j), nil
}
