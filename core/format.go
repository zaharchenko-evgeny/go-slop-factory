package core

import (
	"fmt"
	"os"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// DefaultWorkflowFile is the process of a definition whose factory.yaml does not list any.
const DefaultWorkflowFile = "workflow.yaml"

// WorkflowFormat is one way to describe a process. The kernel runs a WorkflowConfig and nothing else:
// stages, nodes, rules. A format turns its files into one, so what decides the order of the steps is a
// plugin, and delivery, guards, limits and state stay the same under each.
type WorkflowFormat interface {
	Name() string
	// Suffix ends the names of the files of this format, such as ".bpmn". The longest match wins.
	Suffix() string
	// Load adds files, paths inside def.Dir, to def.Workflow. The YAML files are in it already.
	Load(def *Definition, files []string) error
}

// RegisterWorkflowFormat adds a way to describe a process.
func (r *Registry) RegisterWorkflowFormat(f WorkflowFormat) { r.put(kindFormat, f.Name(), f) }

// WorkflowFormats returns the registered formats by name.
func (r *Registry) WorkflowFormats() []WorkflowFormat {
	var out []WorkflowFormat
	for _, name := range r.list(kindFormat) {
		if f, ok := get[WorkflowFormat](r, kindFormat, name); ok {
			out = append(out, f)
		}
	}
	return out
}

// WorkflowFiles are the files that describe the process, relative to the definition directory.
func (fc FactoryConfig) WorkflowFiles() []string {
	if len(fc.Workflow) == 0 {
		return []string{DefaultWorkflowFile}
	}
	return fc.Workflow
}

// yamlWorkflow is WorkflowConfig as it is, the format every registry has.
type yamlWorkflow struct{}

func (yamlWorkflow) Name() string   { return "yaml" }
func (yamlWorkflow) Suffix() string { return ".yaml" }

func (yamlWorkflow) Load(def *Definition, files []string) error {
	for _, file := range files {
		raw, err := ReadDefinitionFile(*def, file)
		if err != nil {
			return err
		}
		var wc WorkflowConfig
		if err := yaml.Unmarshal(raw, &wc); err != nil {
			return fmt.Errorf("parse %s: %w", file, err)
		}
		if err := def.Workflow.Merge(wc); err != nil {
			return fmt.Errorf("%s: %w", file, err)
		}
	}
	return nil
}

// ReadDefinitionFile reads a file of the definition directory.
func ReadDefinitionFile(def Definition, file string) ([]byte, error) {
	path, err := SafeJoin(def.Dir, file)
	if err != nil {
		return nil, err
	}
	raw, err := os.ReadFile(path)
	if err != nil {
		return nil, fmt.Errorf("read %s: %w", file, err)
	}
	return raw, nil
}

// Merge adds other to w. A name that both have is an error, so the files of a process cannot override
// each other.
func (w *WorkflowConfig) Merge(other WorkflowConfig) error {
	if err := mergeMap("node", &w.Nodes, other.Nodes); err != nil {
		return err
	}
	if err := mergeMap("waiting stage", &w.Stages.Waiting, other.Stages.Waiting); err != nil {
		return err
	}
	if err := mergeMap("working stage", &w.Stages.Working, other.Stages.Working); err != nil {
		return err
	}
	for _, s := range other.Stages.Final {
		if !slices.Contains(w.Stages.Final, s) {
			w.Stages.Final = append(w.Stages.Final, s)
		}
	}
	w.Rules = append(w.Rules, other.Rules...)
	if raw, err := yaml.Marshal(other.Settings); err != nil {
		return err
	} else if strings.TrimSpace(string(raw)) != "{}" {
		if old, _ := yaml.Marshal(w.Settings); strings.TrimSpace(string(old)) != "{}" {
			return fmt.Errorf("settings are already in another file")
		}
		w.Settings = other.Settings
	}
	return nil
}

func mergeMap[V any](what string, into *map[string]V, from map[string]V) error {
	if len(from) > 0 && *into == nil {
		*into = make(map[string]V, len(from))
	}
	for name, v := range from {
		if _, dup := (*into)[name]; dup {
			return fmt.Errorf("the %s %q is already in another file", what, name)
		}
		(*into)[name] = v
	}
	return nil
}

// loadWorkflow gives every file to its format: the YAML files first, because the other formats may
// complete what those say.
func loadWorkflow(def *Definition, formats []WorkflowFormat) error {
	byFormat := make([][]string, len(formats))
	for _, file := range def.Factory.WorkflowFiles() {
		best := -1
		for i, f := range formats {
			if strings.HasSuffix(file, f.Suffix()) && (best < 0 || len(f.Suffix()) > len(formats[best].Suffix())) {
				best = i
			}
		}
		if best < 0 {
			return fmt.Errorf("factory.yaml workflow: no plugin reads %q", file)
		}
		byFormat[best] = append(byFormat[best], file)
	}
	for i, f := range formats {
		if len(byFormat[i]) == 0 {
			continue
		}
		if err := f.Load(def, byFormat[i]); err != nil {
			return err
		}
	}
	return nil
}
