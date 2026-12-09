package core

import "fmt"

// limits validates workflow limits and compiles the effects that run when a limit is exceeded.
func (c *compiler) limits() error {
	limits := c.def.Workflow.Settings.Limits
	for _, name := range limits.FixNodes {
		if _, ok := c.def.Workflow.Nodes[name]; !ok {
			return fmt.Errorf("limits.fix_nodes: unknown node %q", name)
		}
	}
	effects, err := compileEffects(limits.OnExceeded)
	if err != nil {
		return fmt.Errorf("limits.on_exceeded: %w", err)
	}
	c.cw.limitEffects = effects
	for _, eff := range effects {
		if eff.Kind == EffectRunStart {
			return fmt.Errorf("limits.on_exceeded cannot start a run")
		}
		c.cw.EffectKinds[eff.Kind] = true
	}
	return nil
}
