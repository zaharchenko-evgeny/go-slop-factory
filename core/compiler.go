package core

import (
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"cel.dev/cel-go/cel"
	"gopkg.in/yaml.v3"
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
}

// CompiledWorkflow is the immutable, validated rule IR for Decide.
// Pure plugin descriptors from Registry are snapshotted here at Compile time so Decide stays zero-I/O.
type CompiledWorkflow struct {
	Definition          Definition
	Stages              map[string]CompiledStage
	Rules               []CompiledRule
	EffectKinds         map[string]bool
	EffectSpecs         map[string]EffectSpec
	TargetResolvers     map[string]TargetResolver
	PreconditionAliases map[string]string
	FactNamespaces      []string
	CELVarProviders     []CELVarProvider
	ReconcileHooks      []ReconcileHook
	ProbeKinds          []string
	WaitWakeEvents      []string
	RunKeyFuncs         []RunKeyFunc
}

// RunKeyFunc contributes an optional domain-specific token (e.g. PR head SHA) to run.start idempotency keys.
type RunKeyFunc func(facts Facts) string

// LoadDefinition reads factory.yaml and workflow.yaml from dir.
func LoadDefinition(dir string) (Definition, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return Definition{}, fmt.Errorf("resolve definition dir: %w", err)
	}
	fBytes, err := os.ReadFile(filepath.Join(abs, "factory.yaml"))
	if err != nil {
		return Definition{}, fmt.Errorf("read factory.yaml: %w", err)
	}
	var fc FactoryConfig
	if err := yaml.Unmarshal(fBytes, &fc); err != nil {
		return Definition{}, fmt.Errorf("parse factory.yaml: %w", err)
	}
	if strings.TrimSpace(fc.Name) == "" {
		return Definition{}, fmt.Errorf("factory.yaml: name is required")
	}
	if len(fc.Trackers) == 0 {
		fc.Trackers = map[string]ProviderConfig{
			"local": {Adapter: "sqlite", Config: map[string]any{"path": filepath.Join(abs, ".factory", "tasks.sqlite")}},
		}
		for name, env := range fc.Environments {
			if env.Tracker == "" {
				env.Tracker = "local"
				fc.Environments[name] = env
			}
		}
	}
	for name, tc := range fc.Trackers {
		if p, ok := tc.Config["path"].(string); ok && p != "" && !filepath.IsAbs(p) {
			if tc.Config == nil {
				tc.Config = map[string]any{}
			}
			tc.Config["path"] = filepath.Join(abs, p)
			fc.Trackers[name] = tc
		}
	}
	wBytes, err := os.ReadFile(filepath.Join(abs, "workflow.yaml"))
	if err != nil {
		return Definition{}, fmt.Errorf("read workflow.yaml: %w", err)
	}
	var wc WorkflowConfig
	if err := yaml.Unmarshal(wBytes, &wc); err != nil {
		return Definition{}, fmt.Errorf("parse workflow.yaml: %w", err)
	}
	return Definition{Dir: abs, Factory: fc, Workflow: wc}, nil
}

// newCELEnv constructs the typed CEL environment from core vars plus plugin-registered namespaces and options.
func newCELEnv(reg *Registry) (*cel.Env, error) {
	opts := []cel.EnvOption{
		cel.Variable("task", cel.MapType(cel.StringType, cel.DynType)),
		cel.Variable("run", cel.DynType),
		cel.Variable("env", cel.MapType(cel.StringType, cel.DynType)),
		cel.Variable("event", cel.MapType(cel.StringType, cel.DynType)),
		cel.Variable("extras", cel.MapType(cel.StringType, cel.DynType)),
		cel.Variable("stage_age_minutes", cel.DoubleType),
	}
	if reg != nil {
		for _, ns := range reg.factNamespaces() {
			opts = append(opts, cel.Variable(ns, cel.DynType))
		}
		opts = append(opts, reg.celOptions()...)
	}
	return cel.NewEnv(opts...)
}

func compileCEL(celEnv *cel.Env, expr string) (cel.Program, error) {
	if strings.TrimSpace(expr) == "" {
		return nil, nil
	}
	ast, iss := celEnv.Compile(expr)
	if iss != nil && iss.Err() != nil {
		return nil, fmt.Errorf("compile CEL %q: %w", expr, iss.Err())
	}
	if ast.OutputType() != cel.BoolType && ast.OutputType() != cel.DynType {
		return nil, fmt.Errorf("CEL %q must return bool, got %s", expr, ast.OutputType())
	}
	prg, err := celEnv.Program(ast)
	if err != nil {
		return nil, fmt.Errorf("build CEL program %q: %w", expr, err)
	}
	return prg, nil
}

// Compile validates a Definition and expands stages, rules, and nodes into a CompiledWorkflow.
// When reg is non-nil, the registered domains' CEL options, fact namespaces, EffectSpecs, and hooks are bound.
func Compile(def Definition, reg *Registry) (*CompiledWorkflow, error) {
	celEnv, err := newCELEnv(reg)
	if err != nil {
		return nil, fmt.Errorf("init CEL environment: %w", err)
	}
	// Validate environments: at most one write repo per environment, and canonical branch patterns cannot use {node}.
	if pat, _ := def.Factory.Defaults.Settings["branch_pattern"].(string); strings.Contains(pat, "{node}") {
		return nil, fmt.Errorf("defaults.settings.branch_pattern %q cannot contain {node}", pat)
	}
	if pat, _ := def.Workflow.Settings.Extra["branch_pattern"].(string); strings.Contains(pat, "{node}") {
		return nil, fmt.Errorf("workflow settings branch_pattern %q cannot contain {node}", pat)
	}
	for envName, envSpec := range def.Factory.Environments {
		if pat, _ := envSpec.Settings["branch_pattern"].(string); strings.Contains(pat, "{node}") {
			return nil, fmt.Errorf("environment %q: branch_pattern %q cannot contain {node}", envName, pat)
		}
		writes := 0
		for _, repo := range envSpec.Repos {
			if repo.Name == "" || repo.URL == "" {
				return nil, fmt.Errorf("environment %q: repo requires name and url", envName)
			}
			if repo.Write {
				writes++
			}
		}
		if writes > 1 {
			return nil, fmt.Errorf("environment %q declares %d writable repos (max 1)", envName, writes)
		}
	}

	cw := &CompiledWorkflow{
		Definition:          def,
		Stages:              map[string]CompiledStage{},
		EffectKinds:         map[string]bool{},
		EffectSpecs:         map[string]EffectSpec{},
		TargetResolvers:     map[string]TargetResolver{},
		PreconditionAliases: map[string]string{},
		ProbeKinds:          []string{EventStageChanged, EventScheduleTick},
	}
	if reg != nil {
		reg.bindDomains(cw)
	}

	// 1. Validate stages (R7: every stage is final, waiting, or working).
	for _, s := range def.Workflow.Stages.Final {
		if _, dup := cw.Stages[s]; dup {
			return nil, fmt.Errorf("duplicate stage %q", s)
		}
		cw.Stages[s] = CompiledStage{Name: s, Kind: StageFinal}
	}
	for name, spec := range def.Workflow.Stages.Waiting {
		if _, dup := cw.Stages[name]; dup {
			return nil, fmt.Errorf("duplicate stage %q", name)
		}
		if strings.TrimSpace(spec.Wait) == "" {
			return nil, fmt.Errorf("waiting stage %q requires a wait CEL condition", name)
		}
		prg, err := compileCEL(celEnv, spec.Wait)
		if err != nil {
			return nil, fmt.Errorf("waiting stage %q: %w", name, err)
		}
		cw.Stages[name] = CompiledStage{Name: name, Kind: StageWaiting, WaitSource: spec.Wait, WaitProg: prg}
	}
	for name, spec := range def.Workflow.Stages.Working {
		if _, dup := cw.Stages[name]; dup {
			return nil, fmt.Errorf("duplicate stage %q", name)
		}
		if strings.TrimSpace(spec.Node) == "" {
			return nil, fmt.Errorf("working stage %q requires an owner node", name)
		}
		timeout, err := spec.ParsedTimeout()
		if err != nil {
			return nil, fmt.Errorf("working stage %q: %w", name, err)
		}
		evPrg, err := compileCEL(celEnv, spec.Evidence)
		if err != nil {
			return nil, fmt.Errorf("working stage %q evidence: %w", name, err)
		}
		cw.Stages[name] = CompiledStage{
			Name:           name,
			Kind:           StageWorking,
			OwnerNode:      spec.Node,
			Timeout:        timeout,
			EvidenceSource: spec.Evidence,
			EvidenceProg:   evPrg,
			NextOnEvidence: spec.NextOnEvidence,
		}
	}

	// 2. Compile top-level flat rules.
	for i, rr := range def.Workflow.Rules {
		id := rr.ID
		if id == "" {
			id = fmt.Sprintf("rule-%d", i+1)
		}
		if len(rr.On) == 0 {
			return nil, fmt.Errorf("rule %q requires at least one 'on' event", id)
		}
		prg, err := compileCEL(celEnv, rr.When)
		if err != nil {
			return nil, fmt.Errorf("rule %q: %w", id, err)
		}
		effects, err := compileEffects(rr.Do)
		if err != nil {
			return nil, fmt.Errorf("rule %q: %w", id, err)
		}
		for _, ef := range effects {
			cw.EffectKinds[ef.Kind] = true
		}
		cw.Rules = append(cw.Rules, CompiledRule{
			ID:           id,
			Environments: toSet(rr.Environments),
			On:           toSet(rr.On),
			WhenSource:   rr.When,
			WhenProg:     prg,
			Do:           effects,
		})
	}

	// 3. Compile agent nodes in deterministic name order into flat start + outcome rules.
	nodeNames := make([]string, 0, len(def.Workflow.Nodes))
	for name := range def.Workflow.Nodes {
		nodeNames = append(nodeNames, name)
	}
	sort.Strings(nodeNames)

	for _, nodeName := range nodeNames {
		node := def.Workflow.Nodes[nodeName]
		envs := def.Workflow.EffectiveEnvironments(node, def.Factory.Environments)
		envSet := toSet(envs)

		if node.Output != "" {
			switch node.Output {
			case OutputReadOnly, OutputPushToSource, OutputPushToNewBranch, OutputCreatePR, OutputAsInstructed:
			default:
				return nil, fmt.Errorf("node %q: invalid output mode %q", nodeName, node.Output)
			}
		}
		if IsolationRank(node.MinIsolation) == 0 {
			return nil, fmt.Errorf("node %q: invalid min_isolation %q: want host, container or microvm", nodeName, node.MinIsolation)
		}
		if node.Schedule != "" {
			if _, err := ParseSchedule(node.Schedule, node.Timezone); err != nil {
				return nil, fmt.Errorf("node %q: %w", nodeName, err)
			}
		} else if node.Timezone != "" {
			if _, err := time.LoadLocation(node.Timezone); err != nil {
				return nil, fmt.Errorf("node %q: invalid timezone %q: %w", nodeName, node.Timezone, err)
			}
		}
		if node.Webhook != "" {
			if _, ok := def.Factory.Webhooks[node.Webhook]; !ok {
				return nil, fmt.Errorf("node %q: unknown webhook %q", nodeName, node.Webhook)
			}
		}
		for _, prev := range node.After {
			if _, ok := def.Workflow.Nodes[prev]; !ok {
				return nil, fmt.Errorf("node %q: after references unknown node %q", nodeName, prev)
			}
		}

		// create-pr nodes must publish to the environment's canonical branch so fact providers observe it.
		if node.Output == OutputCreatePR {
			checkEnvs := envs
			if len(checkEnvs) == 0 {
				checkEnvs = []string{""}
			}
			for _, envName := range checkEnvs {
				prPat, _ := EnvSettings(def, envName)["branch_pattern"].(string)
				runPat, _ := NodeSettings(def, envName, nodeName)["branch_pattern"].(string)
				if strings.Contains(runPat, "{node}") || runPat != prPat {
					return nil, fmt.Errorf("node %q (create-pr): branch_pattern %q must match environment PR branch_pattern %q", nodeName, runPat, prPat)
				}
			}
		}

		startDo := []CompiledEffect{{
			Kind: EffectRunStart,
			Args: map[string]any{
				"node":          nodeName,
				"agent":         node.Agent,
				"output":        string(node.Output),
				"min_isolation": node.MinIsolation,
			},
		}}

		// Entry rules (skip human/manual-only nodes without triggers).
		agentSpec, hasAgent := def.Factory.Agents[node.Agent]
		isHuman := hasAgent && agentSpec.Harness == HarnessHuman
		if !isHuman {
			if len(node.On) > 0 {
				prg, err := compileCEL(celEnv, node.When)
				if err != nil {
					return nil, fmt.Errorf("node %q when: %w", nodeName, err)
				}
				cw.EffectKinds[EffectRunStart] = true
				cw.Rules = append(cw.Rules, CompiledRule{
					ID:           fmt.Sprintf("node:%s:start", nodeName),
					Environments: envSet,
					On:           toSet(node.On),
					Filters:      node.Filters,
					WhenSource:   node.When,
					WhenProg:     prg,
					Do:           startDo,
				})
			}
			if node.Schedule != "" {
				cond := fmt.Sprintf(`event.node == %q`, nodeName)
				if strings.TrimSpace(node.When) != "" {
					cond = fmt.Sprintf("(%s) && (%s)", cond, node.When)
				}
				prg, err := compileCEL(celEnv, cond)
				if err != nil {
					return nil, fmt.Errorf("node %q schedule when: %w", nodeName, err)
				}
				cw.EffectKinds[EffectRunStart] = true
				cw.Rules = append(cw.Rules, CompiledRule{
					ID:           fmt.Sprintf("node:%s:start:schedule", nodeName),
					Environments: envSet,
					On:           map[string]bool{EventScheduleTick: true},
					Filters:      node.Filters,
					WhenSource:   cond,
					WhenProg:     prg,
					Do:           startDo,
				})
			}
			if node.Webhook != "" {
				cond := fmt.Sprintf("event.webhook == %q", node.Webhook)
				if strings.TrimSpace(node.When) != "" {
					cond = fmt.Sprintf("(%s) && (%s)", cond, node.When)
				}
				prg, err := compileCEL(celEnv, cond)
				if err != nil {
					return nil, fmt.Errorf("node %q webhook when: %w", nodeName, err)
				}
				cw.EffectKinds[EffectRunStart] = true
				cw.Rules = append(cw.Rules, CompiledRule{
					ID:           fmt.Sprintf("node:%s:start:webhook", nodeName),
					Environments: envSet,
					On:           map[string]bool{EventWebhook: true},
					Filters:      node.Filters,
					WhenSource:   cond,
					WhenProg:     prg,
					Do:           startDo,
				})
			}
			if len(node.After) > 0 {
				quoted := make([]string, len(node.After))
				for i, prev := range node.After {
					quoted[i] = fmt.Sprintf("%q", prev)
				}
				cond := fmt.Sprintf(`event.node in [%s] && event.outcome != "failed" && event.outcome != "lost"`, strings.Join(quoted, ", "))
				if strings.TrimSpace(node.When) != "" {
					cond = fmt.Sprintf("(%s) && (%s)", cond, node.When)
				}
				prg, err := compileCEL(celEnv, cond)
				if err != nil {
					return nil, fmt.Errorf("node %q after when: %w", nodeName, err)
				}
				cw.EffectKinds[EffectRunStart] = true
				cw.Rules = append(cw.Rules, CompiledRule{
					ID:           fmt.Sprintf("node:%s:start:after", nodeName),
					Environments: envSet,
					On:           map[string]bool{EventRunFinished: true},
					Filters:      node.Filters,
					WhenSource:   cond,
					WhenProg:     prg,
					Do:           startDo,
				})
			}
		}

		// Outcome rules (deterministic sorted order).
		outcomeNames := make([]string, 0, len(node.Outcomes))
		for oname := range node.Outcomes {
			outcomeNames = append(outcomeNames, oname)
		}
		sort.Strings(outcomeNames)

		for _, outcomeName := range outcomeNames {
			spec := node.Outcomes[outcomeName]
			if err := checkElseCycle(nodeName, outcomeName, node.Outcomes); err != nil {
				return nil, err
			}
			baseCond := fmt.Sprintf(`event.node == %q && event.outcome == %q && (event.launch_stage == "" || task.stage == event.launch_stage)`, nodeName, outcomeName)
			if spec.If != "" {
				cond := fmt.Sprintf("(%s) && (%s)", baseCond, spec.If)
				prg, err := compileCEL(celEnv, cond)
				if err != nil {
					return nil, fmt.Errorf("node %q outcome %q if: %w", nodeName, outcomeName, err)
				}
				effects, err := compileEffects(spec.Do)
				if err != nil {
					return nil, fmt.Errorf("node %q outcome %q: %w", nodeName, outcomeName, err)
				}
				for _, ef := range effects {
					cw.EffectKinds[ef.Kind] = true
				}
				cw.Rules = append(cw.Rules, CompiledRule{
					ID:           fmt.Sprintf("node:%s:outcome:%s", nodeName, outcomeName),
					Environments: envSet,
					On:           map[string]bool{EventRunFinished: true},
					WhenSource:   cond,
					WhenProg:     prg,
					Do:           effects,
				})
				if spec.Else != "" {
					elseSpec, ok := node.Outcomes[spec.Else]
					if !ok {
						return nil, fmt.Errorf("node %q outcome %q else references unknown outcome %q", nodeName, outcomeName, spec.Else)
					}
					elseCond := fmt.Sprintf("(%s) && !(%s)", baseCond, spec.If)
					elsePrg, err := compileCEL(celEnv, elseCond)
					if err != nil {
						return nil, fmt.Errorf("node %q outcome %q else: %w", nodeName, outcomeName, err)
					}
					elseEffects, err := compileEffects(elseSpec.Do)
					if err != nil {
						return nil, fmt.Errorf("node %q outcome %q else effects: %w", nodeName, outcomeName, err)
					}
					for _, ef := range elseEffects {
						cw.EffectKinds[ef.Kind] = true
					}
					cw.Rules = append(cw.Rules, CompiledRule{
						ID:           fmt.Sprintf("node:%s:outcome:%s:else:%s", nodeName, outcomeName, spec.Else),
						Environments: envSet,
						On:           map[string]bool{EventRunFinished: true},
						WhenSource:   elseCond,
						WhenProg:     elsePrg,
						Do:           elseEffects,
					})
				}
			} else {
				prg, err := compileCEL(celEnv, baseCond)
				if err != nil {
					return nil, fmt.Errorf("node %q outcome %q: %w", nodeName, outcomeName, err)
				}
				effects, err := compileEffects(spec.Do)
				if err != nil {
					return nil, fmt.Errorf("node %q outcome %q: %w", nodeName, outcomeName, err)
				}
				for _, ef := range effects {
					cw.EffectKinds[ef.Kind] = true
				}
				cw.Rules = append(cw.Rules, CompiledRule{
					ID:           fmt.Sprintf("node:%s:outcome:%s", nodeName, outcomeName),
					Environments: envSet,
					On:           map[string]bool{EventRunFinished: true},
					WhenSource:   baseCond,
					WhenProg:     prg,
					Do:           effects,
				})
			}
		}
	}

	return cw, nil
}

func checkElseCycle(nodeName, start string, outcomes map[string]OutcomeSpec) error {
	seen := map[string]bool{start: true}
	cur := outcomes[start].Else
	for cur != "" {
		if seen[cur] {
			return fmt.Errorf("node %q outcome %q has cyclic else chain via %q", nodeName, start, cur)
		}
		seen[cur] = true
		next, ok := outcomes[cur]
		if !ok {
			return fmt.Errorf("node %q outcome %q else references unknown outcome %q", nodeName, start, cur)
		}
		cur = next.Else
	}
	return nil
}

// compileEffects parses the concise YAML map form, e.g. `- stage.set: approved` or `- review.put: { verdict: approve, expect: { head: $pr.head } }`.
func compileEffects(raw []map[string]any) ([]CompiledEffect, error) {
	out := make([]CompiledEffect, 0, len(raw))
	for _, entry := range raw {
		if len(entry) == 0 {
			continue
		}
		var kind string
		var val any
		var target string
		for k, v := range entry {
			if k == "on" || k == "target" {
				if s, ok := v.(string); ok {
					target = s
				}
				continue
			}
			if kind != "" {
				return nil, fmt.Errorf("effect entry has multiple kinds (%q and %q)", kind, k)
			}
			kind = k
			val = v
		}
		if kind == "" {
			return nil, fmt.Errorf("effect entry missing effect kind")
		}
		ef := CompiledEffect{
			Kind:   kind,
			Target: target,
			Args:   map[string]any{},
			Expect: map[string]any{},
		}
		switch typed := val.(type) {
		case nil:
			// no args
		case map[string]any:
			for ak, av := range typed {
				if ak == "expect" {
					if em, ok := av.(map[string]any); ok {
						ef.Expect = em
					}
					continue
				}
				if ak == "on" || ak == "target" {
					if s, ok := av.(string); ok {
						ef.Target = s
					}
					continue
				}
				ef.Args[ak] = av
			}
		default:
			ef.Args["value"] = typed
		}
		out = append(out, ef)
	}
	return out, nil
}

// ValidateAgainstRegistry performs load-time checks (R3, R18, R19): providers, roles, skills, MCPs, tools, isolation, effects, and plugin hooks.
func ValidateAgainstRegistry(cw *CompiledWorkflow, reg *Registry, surfaceName string) []error {
	var errs []error
	fc := cw.Definition.Factory

	for name, tc := range fc.Trackers {
		if !reg.HasTracker(tc.Adapter) {
			errs = append(errs, fmt.Errorf("tracker %q: unknown adapter %q", name, tc.Adapter))
		}
	}
	for name, ec := range fc.Executors {
		if !reg.HasExecutor(ec.Type) {
			errs = append(errs, fmt.Errorf("executor %q: unknown type %q", name, ec.Type))
		}
	}
	customEffectKinds := map[string]bool{}
	for name, ep := range fc.Effects {
		adapter := ep.Adapter
		if adapter == "" {
			adapter = name
		}
		if !reg.HasEffectHandler(adapter) {
			errs = append(errs, fmt.Errorf("effect plugin %q: unknown adapter %q", name, adapter))
		}
		if rawKinds, ok := ep.Config["kinds"]; ok {
			switch ks := rawKinds.(type) {
			case []string:
				for _, k := range ks {
					customEffectKinds[k] = true
				}
			case []any:
				for _, k := range ks {
					if s, ok := k.(string); ok && s != "" {
						customEffectKinds[s] = true
					}
				}
			}
		}
	}
	for envName, env := range fc.Environments {
		if env.Tracker != "" {
			if _, ok := fc.Trackers[env.Tracker]; !ok {
				errs = append(errs, fmt.Errorf("environment %q: unknown tracker %q", envName, env.Tracker))
			}
		}
		for _, t := range env.Tools {
			if _, ok := fc.Tools[t]; !ok {
				errs = append(errs, fmt.Errorf("environment %q: unknown tool %q", envName, t))
			}
		}
		for _, r := range env.Roles {
			if _, ok := fc.Roles[r]; !ok {
				errs = append(errs, fmt.Errorf("environment %q: unknown standalone role %q", envName, r))
			}
		}
	}
	for roleName, role := range fc.Roles {
		for _, sk := range role.Skills {
			if _, ok := fc.Skills[sk]; !ok {
				errs = append(errs, fmt.Errorf("role %q: unknown skill %q", roleName, sk))
			}
		}
		for _, m := range role.MCPs {
			if _, ok := fc.MCPs[m]; !ok {
				errs = append(errs, fmt.Errorf("role %q: unknown mcp %q", roleName, m))
			}
		}
		for _, t := range role.Tools {
			if _, ok := fc.Tools[t]; !ok {
				errs = append(errs, fmt.Errorf("role %q: unknown tool %q", roleName, t))
			}
		}
	}
	for agentName, ag := range fc.Agents {
		if ag.Harness == HarnessHuman {
			continue
		}
		if ag.Role != "" {
			if _, ok := fc.Roles[ag.Role]; !ok {
				errs = append(errs, fmt.Errorf("agent %q: unknown role %q", agentName, ag.Role))
			}
		}
		h := ag.Harness
		if h == "" {
			h = fc.Defaults.Harness
		}
		if h != "" {
			if _, ok := reg.Agent(h); !ok {
				errs = append(errs, fmt.Errorf("agent %q: unknown harness %q", agentName, h))
			}
		}
	}

	// Surface & executor capability checks.
	if surfaceName == "" {
		surfaceName = fc.Surface
	}
	if surfaceName != "" {
		sc, ok := fc.Surfaces[surfaceName]
		if !ok {
			if reg.HasSurface(surfaceName) {
				sc = SurfaceConfig{Type: surfaceName}
			} else {
				errs = append(errs, fmt.Errorf("unknown surface %q", surfaceName))
			}
		}
		if sc.Journal != "" && !reg.HasJournal(sc.Journal) {
			errs = append(errs, fmt.Errorf("surface %q: unknown journal %q", surfaceName, sc.Journal))
		}
		if sc.Type != "" {
			surf, err := reg.NewSurface(surfaceName, sc)
			if err != nil {
				errs = append(errs, err)
			} else {
				supported := toSet(surf.SupportedEffects())
				if len(supported) > 0 {
					for kind := range cw.EffectKinds {
						if !supported[kind] && !customEffectKinds[kind] {
							errs = append(errs, fmt.Errorf("effect %q is not supported on surface %q", kind, surfaceName))
						}
					}
				}
				if es, ok := surf.(ExecutorSurface); ok {
					errs = append(errs, checkIsolation(cw, reg, es.ExecutorName())...)
				}
			}
		}
	}

	for _, hook := range reg.validateHooks() {
		errs = append(errs, hook(cw, reg, surfaceName)...)
	}
	return errs
}

// checkIsolation reports nodes whose min_isolation is above the caps of executor exName.
func checkIsolation(cw *CompiledWorkflow, reg *Registry, exName string) []error {
	ec, ok := cw.Definition.Factory.Executors[exName]
	if exName == "" || !ok {
		return nil
	}
	ex, err := reg.NewExecutor(exName, ec)
	if err != nil {
		return nil
	}
	var errs []error
	capRank := IsolationRank(ex.Caps().Isolation)
	for nodeName, node := range cw.Definition.Workflow.Nodes {
		if node.MinIsolation != "" && IsolationRank(node.MinIsolation) > capRank {
			errs = append(errs, fmt.Errorf("node %q requires isolation %q, but executor %q provides %q",
				nodeName, node.MinIsolation, exName, ex.Caps().Isolation))
		}
	}
	return errs
}

func toSet(items []string) map[string]bool {
	if len(items) == 0 {
		return nil
	}
	s := make(map[string]bool, len(items))
	for _, it := range items {
		s[it] = true
	}
	return s
}

// ReloadableWorkflow keeps the last valid CompiledWorkflow active when an edit fails validation.
type ReloadableWorkflow struct {
	mu       sync.RWMutex
	dir      string
	reg      *Registry
	current  *CompiledWorkflow
	lastErr  error
	loadedAt time.Time
}

func NewReloadableWorkflow(dir string, reg *Registry) (*ReloadableWorkflow, error) {
	rw := &ReloadableWorkflow{dir: dir, reg: reg}
	if err := rw.Reload(); err != nil {
		return nil, err
	}
	return rw, nil
}

// Reload re-reads and compiles the definition. On failure, the prior valid workflow remains active.
func (rw *ReloadableWorkflow) Reload() error {
	def, err := LoadDefinition(rw.dir)
	if err != nil {
		rw.mu.Lock()
		rw.lastErr = err
		rw.mu.Unlock()
		return err
	}
	cw, err := Compile(def, rw.reg)
	if err != nil {
		rw.mu.Lock()
		rw.lastErr = err
		rw.mu.Unlock()
		return err
	}
	rw.mu.Lock()
	rw.current = cw
	rw.lastErr = nil
	rw.loadedAt = time.Now()
	rw.mu.Unlock()
	return nil
}

func (rw *ReloadableWorkflow) Current() *CompiledWorkflow {
	rw.mu.RLock()
	defer rw.mu.RUnlock()
	return rw.current
}

func (rw *ReloadableWorkflow) LastError() error {
	rw.mu.RLock()
	defer rw.mu.RUnlock()
	return rw.lastErr
}
