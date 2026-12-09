package core

import (
	"fmt"
	"slices"
	"strings"

	"cel.dev/cel-go/cel"
)

// compiler holds the state of one Compile call.
type compiler struct {
	def     Definition
	reg     *Registry
	env     *cel.Env
	cw      *CompiledWorkflow
	usesRun bool
}

// Compile validates a Definition and expands stages, rules, and nodes into a CompiledWorkflow.
// When reg is non-nil, the registered domains' CEL options, fact namespaces, EffectSpecs, and hooks are bound.
func Compile(def Definition, reg *Registry) (*CompiledWorkflow, error) {
	celEnv, err := newCELEnv(reg)
	if err != nil {
		return nil, fmt.Errorf("init CEL environment: %w", err)
	}
	if err := checkEnvironmentRepos(def); err != nil {
		return nil, err
	}
	c := &compiler{def: def, reg: reg, env: celEnv, cw: &CompiledWorkflow{
		Definition:          def,
		Stages:              map[string]CompiledStage{},
		EffectKinds:         map[string]bool{},
		EffectSpecs:         map[string]EffectSpec{},
		TargetResolvers:     map[string]TargetResolver{},
		PreconditionAliases: map[string]string{},
	}}
	c.cw.bindEvents(def, c.domains())
	if reg != nil {
		reg.bindDomains(c.cw)
	}
	for _, step := range []func() error{c.sections, c.stages, c.rules, c.nodes, c.checkEvents, c.limits} {
		if err := step(); err != nil {
			return nil, err
		}
	}
	c.cw.needsRunStats = c.cw.usesRunStats(c.usesRun)
	return c.cw, nil
}

// checkEnvironmentRepos enforces named repos and at most one write repo per environment.
func checkEnvironmentRepos(def Definition) error {
	for envName, envSpec := range def.Factory.Environments {
		writes := 0
		for _, repo := range envSpec.Repos {
			if repo.Name == "" || repo.URL == "" {
				return fmt.Errorf("environment %q: repo requires name and url", envName)
			}
			if repo.Write {
				writes++
			}
		}
		if writes > 1 {
			return fmt.Errorf("environment %q declares %d writable repos (max 1)", envName, writes)
		}
	}
	return nil
}

// expr compiles a CEL condition and records whether it reads `run`.
func (c *compiler) expr(src string) (cel.Program, error) {
	prg, usesRun, err := compileCEL(c.env, src)
	if err != nil {
		return nil, err
	}
	if usesRun {
		c.usesRun = true
	}
	return prg, nil
}

// addRule appends r; track records its effect kinds in EffectKinds.
func (c *compiler) addRule(r CompiledRule, track bool) {
	if track {
		for _, ef := range r.Do {
			c.cw.EffectKinds[ef.Kind] = true
		}
	}
	c.cw.Rules = append(c.cw.Rules, r)
}

// and joins two CEL conditions with a conjunction.
func and(a, b string) string { return fmt.Sprintf("(%s) && (%s)", a, b) }

// stages validates every stage (R7: final, waiting, or working) and compiles wait/evidence programs.
func (c *compiler) stages() error {
	st := c.def.Workflow.Stages
	for _, s := range st.Final {
		if err := c.claimStage(s); err != nil {
			return err
		}
		c.cw.Stages[s] = CompiledStage{Name: s, Kind: StageFinal}
	}
	for name, spec := range st.Waiting {
		if err := c.claimStage(name); err != nil {
			return err
		}
		if strings.TrimSpace(spec.Wait) == "" {
			return fmt.Errorf("waiting stage %q requires a wait CEL condition", name)
		}
		prg, err := c.expr(spec.Wait)
		if err != nil {
			return fmt.Errorf("waiting stage %q: %w", name, err)
		}
		c.cw.Stages[name] = CompiledStage{Name: name, Kind: StageWaiting, WaitSource: spec.Wait, WaitProg: prg}
	}
	for name, spec := range st.Working {
		if err := c.claimStage(name); err != nil {
			return err
		}
		if strings.TrimSpace(spec.Node) == "" {
			return fmt.Errorf("working stage %q requires an owner node", name)
		}
		timeout, err := spec.ParsedTimeout()
		if err != nil {
			return fmt.Errorf("working stage %q: %w", name, err)
		}
		evPrg, err := c.expr(spec.Evidence)
		if err != nil {
			return fmt.Errorf("working stage %q evidence: %w", name, err)
		}
		c.cw.Stages[name] = CompiledStage{
			Name:           name,
			Kind:           StageWorking,
			OwnerNode:      spec.Node,
			Timeout:        timeout,
			EvidenceSource: spec.Evidence,
			EvidenceProg:   evPrg,
			NextOnEvidence: spec.NextOnEvidence,
		}
	}
	return nil
}

func (c *compiler) claimStage(name string) error {
	if _, dup := c.cw.Stages[name]; dup {
		return fmt.Errorf("duplicate stage %q", name)
	}
	return nil
}

// rules compiles the authored flat rules, then the domain-contributed ones. Only authored
// rules record their effect kinds in EffectKinds.
func (c *compiler) rules() error {
	rawRules := append([]RawRule(nil), c.def.Workflow.Rules...)
	authored := len(rawRules)
	if c.reg != nil {
		rawRules = append(rawRules, c.reg.domainRules()...)
	}
	for i, rr := range rawRules {
		id := rr.ID
		if id == "" {
			id = fmt.Sprintf("rule-%d", i+1)
		}
		if len(rr.On) == 0 {
			return fmt.Errorf("rule %q requires at least one 'on' event", id)
		}
		prg, err := c.expr(rr.When)
		if err != nil {
			return fmt.Errorf("rule %q: %w", id, err)
		}
		effects, err := compileEffects(rr.Do)
		if err != nil {
			return fmt.Errorf("rule %q: %w", id, err)
		}
		c.addRule(CompiledRule{
			ID:           id,
			Environments: toSet(rr.Environments),
			On:           toSet(rr.On),
			WhenSource:   rr.When,
			WhenProg:     prg,
			Do:           effects,
			Authored:     i < authored,
		}, i < authored)
		if i < authored {
			c.cw.Triggers = append(c.cw.Triggers, CompiledTrigger{Node: RuleSitePrefix + id, Kinds: slices.Clone(rr.On),
				Environments: c.environments(toSet(rr.Environments)), RuleID: id})
		}
	}
	return nil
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
