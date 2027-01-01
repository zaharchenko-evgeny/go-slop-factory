// Package bpmn lets a factory describe its process as a BPMN 2.0 diagram. It has no engine of its own:
// Expand turns the diagram into the stages, nodes and rules of the workflow when the definition is
// loaded, and the kernel runs those like any other.
//
// The diagram says what follows what. workflow.yaml says how a step works, under the ID of the step.
package bpmn

import (
	"fmt"
	"os"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// Section is the factory.yaml key this plugin owns: the list of .bpmn files of the definition.
const Section = "bpmn"

// Plugin claims the `bpmn` section.
func Plugin() core.Plugin { return plugin{} }

type plugin struct{}

func (plugin) Name() string { return Section }

func (plugin) Register(r *core.Registry) error {
	r.RegisterDomain(core.Domain{Name: Section, Sections: []string{Section}})
	return nil
}

// Expand adds the processes of the .bpmn files listed in factory.yaml to def.Workflow.
func Expand(def *core.Definition) error {
	var files []string
	if _, err := def.Factory.Section(Section, &files); err != nil {
		return fmt.Errorf("factory.yaml: %s must list .bpmn files: %w", Section, err)
	}
	tr := newTranslator(def)
	for _, file := range files {
		path, err := core.SafeJoin(def.Dir, file)
		if err != nil {
			return fmt.Errorf("bpmn %q: %w", file, err)
		}
		raw, err := os.ReadFile(path)
		if err != nil {
			return fmt.Errorf("read bpmn: %w", err)
		}
		procs, err := parse(raw)
		if err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
		for _, p := range procs {
			if err := tr.add(p); err != nil {
				return fmt.Errorf("%s: %w", file, err)
			}
		}
	}
	if len(files) > 0 {
		def.Workflow = tr.workflow()
	}
	return nil
}
