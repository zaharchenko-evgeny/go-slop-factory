package cli

import (
	"fmt"
	"os"
	"sort"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/notifications"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// DoctorFinding is one actionable diagnostic produced by `factory doctor`.
type DoctorFinding struct {
	Level   string `json:"level"` // "error", "warn"
	Check   string `json:"check"`
	Message string `json:"message"`
	Fix     string `json:"fix"`
}

// DoctorReport summarizes all static and environment checks for a factory definition.
type DoctorReport struct {
	Factory  string          `json:"factory"`
	Surface  string          `json:"surface"`
	OK       bool            `json:"ok"`
	Findings []DoctorFinding `json:"findings"`
}

func (a *App) cmdDoctor(dir, surfaceOverride string, jsonOut bool) error {
	report := DoctorReport{OK: true, Findings: []DoctorFinding{}}

	def, err := plugins.LoadDefinition(dir)
	if err != nil {
		report.OK = false
		report.Findings = append(report.Findings, DoctorFinding{
			Level:   "error",
			Check:   "definition",
			Message: err.Error(),
			Fix:     "fix syntax or required fields in factory.yaml / workflow.yaml",
		})
		return a.emitDoctor(report, jsonOut)
	}
	report.Factory = def.Factory.Name
	surfName := surfaceOverride
	if surfName == "" {
		surfName = def.Factory.Surface
	}
	if surfName == "" {
		surfName = "local"
	}
	report.Surface = surfName

	cw, err := core.Compile(def, a.Reg)
	if err != nil {
		report.OK = false
		report.Findings = append(report.Findings, DoctorFinding{
			Level:   "error",
			Check:   "compile",
			Message: err.Error(),
			Fix:     "fix the invalid stage, node, or CEL expression in workflow.yaml",
		})
		return a.emitDoctor(report, jsonOut)
	}

	// 1. Registry, plugins, effects, and isolation caps.
	for _, regErr := range core.ValidateAgainstRegistry(cw, a.Reg, surfName) {
		report.OK = false
		report.Findings = append(report.Findings, DoctorFinding{
			Level:   "error",
			Check:   "plugins",
			Message: regErr.Error(),
			Fix:     "register the missing plugin or align factory.yaml/workflow.yaml with supported surface effects and isolation caps",
		})
	}

	// 2. Notification channel resolution.
	if nc := def.Factory.Notifications; nc != nil {
		registered := map[string]bool{}
		for _, ch := range notifications.ListChannels(a.Reg) {
			registered[ch] = true
		}
		for chName, chCfg := range nc.Channels {
			adapter := chName
			if t, ok := chCfg["type"].(string); ok && t != "" {
				adapter = t
			}
			if !registered[adapter] {
				report.OK = false
				report.Findings = append(report.Findings, DoctorFinding{
					Level:   "error",
					Check:   "notifications",
					Message: fmt.Sprintf("notification channel %q uses unknown adapter %q", chName, adapter),
					Fix:     fmt.Sprintf("register channel plugin %q or use one of %v", adapter, notifications.ListChannels(a.Reg)),
				})
			}
		}
	}

	// 3. Skill checksums.
	for _, skErr := range runtimekit.VerifySkillChecksums(def) {
		report.OK = false
		report.Findings = append(report.Findings, DoctorFinding{
			Level:   "error",
			Check:   "skills",
			Message: skErr.Error(),
			Fix:     "update the vendored skill files or refresh sha256 in factory.yaml",
		})
	}

	// 4. Role prompt template parsing & prompt_lines budgets.
	roleNames := make([]string, 0, len(def.Factory.Roles))
	for r := range def.Factory.Roles {
		roleNames = append(roleNames, r)
	}
	sort.Strings(roleNames)
	for _, r := range roleNames {
		if _, err := runtimekit.RenderRolePrompt(def, r, map[string]any{
			"settings":    def.Factory.Defaults.Settings,
			"environment": map[string]any{"repositories": []any{}},
			"node":        map[string]any{},
		}); err != nil {
			report.OK = false
			report.Findings = append(report.Findings, DoctorFinding{
				Level:   "error",
				Check:   "prompts",
				Message: fmt.Sprintf("role %q prompt failed to render: %v", r, err),
				Fix:     fmt.Sprintf("create or fix roles/%s/role.md template syntax", r),
			})
		}
	}
	for _, bErr := range runtimekit.CheckPromptBudgets(def) {
		report.OK = false
		report.Findings = append(report.Findings, DoctorFinding{
			Level:   "error",
			Check:   "prompt-budget",
			Message: bErr.Error(),
			Fix:     "trim the file below workflow.settings.limits.prompt_lines",
		})
	}

	// 5. Required environment variables / credentials (warn on missing local secrets so offline doctor stays actionable).
	envVars := map[string]core.EnvVarSpec{}
	for k, v := range def.Factory.Defaults.Env {
		envVars[k] = v
	}
	for _, role := range def.Factory.Roles {
		for k, v := range role.Env {
			envVars[k] = v
		}
	}
	var keys []string
	for k := range envVars {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		spec := envVars[k]
		if spec.Required && os.Getenv(k) == "" {
			report.Findings = append(report.Findings, DoctorFinding{
				Level:   "warn",
				Check:   "credentials",
				Message: fmt.Sprintf("required env var %s is not set", k),
				Fix:     fmt.Sprintf("export %s before running against live trackers/surfaces", k),
			})
		}
	}

	return a.emitDoctor(report, jsonOut)
}

func (a *App) emitDoctor(r DoctorReport, jsonOut bool) error {
	if jsonOut {
		if err := writeJSON(a.Stdout, r); err != nil {
			return err
		}
	} else {
		status := "OK"
		if !r.OK {
			status = "FAIL"
		}
		fmt.Fprintf(a.Stdout, "doctor: %s (factory=%s surface=%s findings=%d)\n", status, r.Factory, r.Surface, len(r.Findings))
		for _, f := range r.Findings {
			fmt.Fprintf(a.Stdout, "  [%s] %s: %s\n         fix: %s\n", f.Level, f.Check, f.Message, f.Fix)
		}
	}
	if !r.OK {
		return &ExitError{Code: 1, Err: fmt.Errorf("doctor found blocking errors")}
	}
	return nil
}
