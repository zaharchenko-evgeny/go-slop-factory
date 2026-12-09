package ui

import (
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

// RunJournal is a journal the UI reads runs from and closes when it opened it.
type RunJournal interface {
	runtimekit.RunStore
	Close() error
}

// Options configures a Server.
type Options struct {
	Engine           *core.Engine
	Journal          runtimekit.RunStore                          // optional: nil in read-only tracker mode
	StateDir         *statekit.StateDir                           // optional: enables run logs and the "current" factory marker
	FactoriesBaseDir string                                       // optional: enables the --all overview
	JournalOpener    func(factoryName string) (RunJournal, error) // opens a factory's journal for --all; nil hides run counts
	Now              func() time.Time
}
