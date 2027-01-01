package core

import (
	"time"

	"cel.dev/cel-go/cel"
)

// CompiledEffect is an authored effect template ready for Decide interpolation.
type CompiledEffect struct {
	Kind   string
	Target string // optional override: "task", "env", or plugin-defined like "pr"
	Args   map[string]any
	Expect map[string]any
}

// CompiledRule is one flat rule evaluated by Decide.
type CompiledRule struct {
	ID           string
	Environments map[string]bool // empty means all environments
	On           map[string]bool
	Filters      map[string]string
	WhenSource   string
	WhenProg     cel.Program
	Do           []CompiledEffect
	// Probe is the event data that satisfies a node start rule; NodeProbeEvents reads it.
	Probe map[string]any
	// Node names the node a start, outcome or action rule belongs to; Authored marks a rule written in workflow.yaml.
	Node     string
	Authored bool
}

// StageKind is the section of workflow.yaml stages a stage is declared in.
type StageKind string

const (
	StageFinal   StageKind = "final"
	StageWaiting StageKind = "waiting"
	StageWorking StageKind = "working"
)

// CompiledStage records validated stage metadata and compiled wait/evidence CEL programs.
type CompiledStage struct {
	Name           string
	Kind           StageKind
	OwnerNode      string
	Timeout        time.Duration
	WaitSource     string
	WaitProg       cel.Program
	EvidenceSource string
	EvidenceProg   cel.Program
	NextOnEvidence string
	PausedSource   string
	PausedProg     cel.Program
}

// CompiledWorkflow is the immutable, validated rule IR for Decide.
// Pure plugin descriptors from Registry are snapshotted here at Compile time so Decide stays zero-I/O.
type CompiledWorkflow struct {
	limitEffects        []CompiledEffect
	eventOwners         map[string]string // event kind -> declaring domain
	needsRunStats       bool
	Definition          Definition
	Stages              map[string]CompiledStage
	Rules               []CompiledRule
	Triggers            []CompiledTrigger
	EffectSpecs         map[string]EffectSpec
	EventSpecs          map[string]EventSpec
	TargetResolvers     map[string]TargetResolver
	PreconditionAliases map[string]string
	FactNamespaces      []string
	CELVarProviders     []CELVarProvider
	ReconcileHooks      []ReconcileHook
	ProbeKinds          []string
	WaitWakeEvents      []string
	RunKeyFuncs         []RunKeyFunc
	FilterMatchers      []FilterMatcher
}

// RunKeyFunc contributes an optional domain-specific token (e.g. PR head SHA) to run.start idempotency keys.
type RunKeyFunc func(facts Facts) string
