package processkit

import (
	"maps"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// extraEntryStage is the key under settings.extra with the stage in which a new task starts.
const extraEntryStage = "entry_stage"

// EntryStage is the stage in which a new task starts, empty when the process does not say.
func EntryStage(wf core.WorkflowConfig) string {
	stage, _ := wf.Settings.Extra[extraEntryStage].(string)
	return stage
}

// SetEntryStage names the stage in which a new task starts. One that workflow.yaml names stays.
func SetEntryStage(wf *core.WorkflowConfig, stage string) {
	if stage == "" || EntryStage(*wf) != "" {
		return
	}
	extra := maps.Clone(wf.Settings.Extra)
	if extra == nil {
		extra = map[string]any{}
	}
	extra[extraEntryStage] = stage
	wf.Settings.Extra = extra
}
