package vcs

import (
	"fmt"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// OutputMode is what a node does with its changes.
type OutputMode string

const (
	OutputReadOnly        OutputMode = "read-only"
	OutputCreatePR        OutputMode = "create-pr"
	OutputPushToSource    OutputMode = "push-to-source"
	OutputPushToNewBranch OutputMode = "push-to-new-branch"
	OutputAsInstructed    OutputMode = "as-instructed"
)

// Pushes reports whether a node with this mode publishes its commits.
func (m OutputMode) Pushes() bool {
	return m == OutputCreatePR || m == OutputPushToSource || m == OutputPushToNewBranch
}

// Node keys that this domain claims in core.NodeSpec.Config.
const (
	keyOutput              = "output"
	keyResultsBranchPrefix = "results_branch_prefix"
)

type nodeKeys struct {
	Output              OutputMode `yaml:"output"`
	ResultsBranchPrefix string     `yaml:"results_branch_prefix"`
}

func decodeNode(node core.NodeSpec) (nodeKeys, error) {
	var k nodeKeys
	err := node.Decode(&k)
	return k, err
}

// NodeOutput returns the node's output mode; it is empty when the node sets none.
func NodeOutput(node core.NodeSpec) OutputMode {
	k, _ := decodeNode(node)
	return k.Output
}

// ResultsBranchPrefix returns the node's results_branch_prefix.
func ResultsBranchPrefix(node core.NodeSpec) string {
	k, _ := decodeNode(node)
	return k.ResultsBranchPrefix
}

// planNode validates the node's output keys and passes the mode on as the run.start arg.
func planNode(_ core.Definition, _ string, node core.NodeSpec) (core.NodePlan, error) {
	k, err := decodeNode(node)
	if err != nil {
		return core.NodePlan{}, err
	}
	switch k.Output {
	case "", OutputReadOnly, OutputPushToSource, OutputPushToNewBranch, OutputCreatePR, OutputAsInstructed:
	default:
		return core.NodePlan{}, fmt.Errorf("invalid output mode %q", k.Output)
	}
	return core.NodePlan{StartArgs: map[string]any{"output": string(k.Output)}}, nil
}
