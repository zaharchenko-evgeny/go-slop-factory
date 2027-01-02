// Package bpmn lets a factory describe its process as a BPMN 2.0 diagram. It has no engine of its own:
// Load turns the diagram into the stages, nodes and rules of the workflow when the definition is
// loaded, and the kernel runs those like any other.
//
// The diagram says what follows what. workflow.yaml says how a step works, under the ID of the step.
package bpmn

import (
	"fmt"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/processkit"
)

const name = "bpmn"

// Plugin registers the .bpmn format of a process.
func Plugin() core.Plugin { return plugin{} }

type plugin struct{}

func (plugin) Name() string { return name }

func (plugin) Register(r *core.Registry) error {
	r.RegisterWorkflowFormat(Format{})
	return nil
}

// Format reads the processes of .bpmn files.
type Format struct{}

func (Format) Name() string   { return name }
func (Format) Suffix() string { return ".bpmn" }

// Load adds the processes of files to def.Workflow.
func (Format) Load(def *core.Definition, files []string) error {
	tr := newTranslator(def)
	type source struct {
		file string
		p    *process
	}
	var all []source
	for _, file := range files {
		raw, err := core.ReadDefinitionFile(*def, file)
		if err != nil {
			return err
		}
		procs, err := parse(raw)
		if err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
		for _, p := range procs {
			all = append(all, source{file, p})
		}
	}
	// A process can call another and wake it with a signal, so all are known before one is translated.
	for _, step := range []func(*process) error{tr.index, tr.people, tr.checkLoops, tr.translate} {
		for _, s := range all {
			if err := step(s.p); err != nil {
				return fmt.Errorf("%s: %w", s.file, err)
			}
		}
	}
	procs := make([]*process, len(all))
	for i, s := range all {
		procs[i] = s.p
	}
	entry, err := tr.entryStage(procs)
	if err != nil {
		return err
	}
	if err := tr.finishSignals(); err != nil {
		return err
	}
	def.Workflow = tr.workflow()
	processkit.SetEntryStage(&def.Workflow, entry)
	return nil
}
