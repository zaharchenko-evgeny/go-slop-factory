package cli

import (
	"bytes"
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"os"
	"os/exec"
	"sort"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/embedded"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/notifications"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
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

func (a *App) cmdDoctor(ctx context.Context, dir, surfaceOverride string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	surface := fs.String("surface", surfaceOverride, "surface to check (default: the configured surface)")
	fs.BoolVar(&jsonOut, "json", jsonOut, "output JSON")
	if err := fs.Parse(args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	report := DoctorReport{OK: true, Findings: []DoctorFinding{}}
	def, cw, errs := a.checkDefinition(dir)
	report.Factory = def.Factory.Name
	name, _ := resolveSurfaceConfig(def, *surface)
	report.Surface = name
	if len(errs) == 0 {
		errs = a.checkSurface(cw, name).Errors
	}
	for _, e := range errs {
		report.OK = false
		report.Findings = append(report.Findings, DoctorFinding{Level: "error", Check: e.Check, Message: e.Message, Fix: e.Fix})
	}
	if cw == nil {
		return a.emitDoctor(report, jsonOut)
	}
	a.doctorNotifications(&report, def)
	doctorSkills(&report, def)
	doctorPrompts(&report, def)
	doctorAirStartup(&report, def, name)
	doctorSetupScript(&report, def, name)
	a.doctorCredentials(&report, def, name)
	doctorDefinitionTree(&report, def)
	a.doctorGraph(ctx, &report, cw)
	return a.emitDoctor(report, jsonOut)
}

// doctorGraph reads every environment's tracker and reports a cycle, a blocker that does not exist,
// and a waiting task whose blockers are all closed. A factory that cannot open skips the check.
func (a *App) doctorGraph(ctx context.Context, report *DoctorReport, cw *core.CompiledWorkflow) {
	eng, err := core.NewEngine(cw, a.Reg, core.EngineOptions{})
	if err != nil {
		return
	}
	defer eng.Close()
	waiting := map[string]bool{}
	for stage := range cw.Definition.Workflow.Stages.Waiting {
		waiting[stage] = true
	}
	envNames := make([]string, 0, len(cw.Definition.Factory.Environments))
	for name := range cw.Definition.Factory.Environments {
		envNames = append(envNames, name)
	}
	sort.Strings(envNames)
	for _, envName := range envNames {
		env := cw.Definition.Factory.Environments[envName]
		tr, ok := eng.Tracker(env.Tracker)
		if !ok {
			continue
		}
		refs, err := tr.ListActive(ctx, env.Scope)
		if err != nil {
			report.Findings = append(report.Findings, DoctorFinding{
				Level: "warn", Check: "graph",
				Message: fmt.Sprintf("tracker %s: cannot list tasks: %v", env.Tracker, err),
				Fix:     "check the tracker credentials and network, or run doctor where the tracker is reachable",
			})
			continue
		}
		problems, err := trackerkit.CheckGraph(ctx, tr, refs, waiting)
		if err != nil {
			report.Findings = append(report.Findings, DoctorFinding{
				Level: "warn", Check: "graph",
				Message: fmt.Sprintf("tracker %s: cannot read the task graph: %v", env.Tracker, err),
				Fix:     "check the tracker credentials and network, then rerun doctor",
			})
			continue
		}
		for _, p := range problems {
			finding := DoctorFinding{
				Level:   "error",
				Check:   "graph",
				Message: fmt.Sprintf("tracker %s task %s: %s", p.Tracker, p.Task, p.Detail),
				Fix:     "create the missing blocker or drop its ref, or break the cycle by removing one edge",
			}
			if p.Kind == trackerkit.GraphStalled {
				finding.Level = "warn"
				finding.Fix = "move the task on, or check why its gate did not fire"
			}
			if finding.Level == "error" {
				report.OK = false
			}
			report.Findings = append(report.Findings, finding)
		}
	}
}

// doctorDefinitionTree warns when the definition checkout has uncommitted changes: a run reads the
// definition from disk, but its workspace and its checks use the committed tree.
func doctorDefinitionTree(report *DoctorReport, def core.Definition) {
	out, err := exec.Command("git", "-C", def.Dir, "status", "--porcelain").Output()
	if err != nil || len(bytes.TrimSpace(out)) == 0 {
		return
	}
	report.Findings = append(report.Findings, DoctorFinding{
		Level:   "warn",
		Check:   "definition-tree",
		Message: fmt.Sprintf("definition checkout %s has uncommitted changes", def.Dir),
		Fix:     "commit or stash them: a run's tools and checks measure the run's workspace, and only factory setup measures this tree",
	})
}

// doctorNotifications checks that every notification channel resolves to a registered adapter.
func (a *App) doctorNotifications(report *DoctorReport, def core.Definition) {
	nc, err := notifications.Of(def.Factory)
	if err != nil {
		report.OK = false
		report.Findings = append(report.Findings, DoctorFinding{Level: "error", Check: "notifications", Message: err.Error(), Fix: "fix the notifications section of factory.yaml"})
		return
	}
	if nc == nil {
		return
	}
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

// doctorSkills checks the vendored skill files against their sha256 checksums.
func doctorSkills(report *DoctorReport, def core.Definition) {
	for _, skErr := range runtimekit.VerifySkillChecksums(def) {
		report.OK = false
		report.Findings = append(report.Findings, DoctorFinding{
			Level:   "error",
			Check:   "skills",
			Message: skErr.Error(),
			Fix:     "update the vendored skill files or refresh sha256 in factory.yaml",
		})
	}
}

// doctorAirStartup checks the startup script of the selected Air surface: Air installs the pinned
// engine and the environment's tools from it. The script lives in the repository root, where Air
// runs it, which is above a definition kept in a subdirectory.
func doctorAirStartup(report *DoctorReport, def core.Definition, selected string) {
	sc, ok := def.Factory.Surfaces[selected]
	if !ok || sc.Type != "air" {
		return
	}
	p := embedded.AirStartupPath(def.Dir)
	info, err := os.Stat(p)
	if err != nil {
		msg := fmt.Sprintf("surface %s: %s is missing from the repository root", selected, embedded.AirStartupScript)
		if !errors.Is(err, fs.ErrNotExist) {
			msg = fmt.Sprintf("surface %s: cannot read %s: %v", selected, embedded.AirStartupScript, err)
		}
		report.OK = false
		report.Findings = append(report.Findings, DoctorFinding{
			Level:   "error",
			Check:   "air-startup",
			Message: msg,
			Fix:     fmt.Sprintf("add %s (factory init scaffolds it with --surface air)", p),
		})
		return
	}
	if info.Mode().Perm()&0o111 == 0 {
		report.OK = false
		report.Findings = append(report.Findings, DoctorFinding{
			Level:   "error",
			Check:   "air-startup",
			Message: fmt.Sprintf("surface %s: %s is not executable", selected, embedded.AirStartupScript),
			Fix:     "chmod +x " + p,
		})
	}
}

// doctorSetupScript checks the team setup script beside the definition: every surface starts a
// target from it, and it must work before a factory binary is installed.
func doctorSetupScript(report *DoctorReport, def core.Definition, selected string) {
	p := embedded.TeamSetupPath(def.Dir)
	info, err := os.Stat(p)
	if err != nil {
		msg := fmt.Sprintf("surface %s: %s is missing from the definition directory", selected, embedded.TeamSetupScript)
		if !errors.Is(err, fs.ErrNotExist) {
			msg = fmt.Sprintf("surface %s: cannot read %s: %v", selected, embedded.TeamSetupScript, err)
		}
		report.OK = false
		report.Findings = append(report.Findings, DoctorFinding{
			Level:   "error",
			Check:   "setup-script",
			Message: msg,
			Fix:     fmt.Sprintf("add %s (factory init scaffolds it)", p),
		})
		return
	}
	if info.Mode().Perm()&0o111 == 0 {
		report.OK = false
		report.Findings = append(report.Findings, DoctorFinding{
			Level:   "error",
			Check:   "setup-script",
			Message: fmt.Sprintf("surface %s: %s is not executable", selected, embedded.TeamSetupScript),
			Fix:     "chmod +x " + p,
		})
	}
}

// doctorPrompts checks that each role prompt renders and fits the prompt_lines budget.
func doctorPrompts(report *DoctorReport, def core.Definition) {
	rk := runtimekit.Config(def)
	roleNames := make([]string, 0, len(rk.Roles))
	for r := range rk.Roles {
		roleNames = append(roleNames, r)
	}
	sort.Strings(roleNames)
	for _, r := range roleNames {
		if _, err := runtimekit.RenderRolePrompt(def, r, map[string]any{
			"settings":    rk.Defaults.Settings,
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
}

// doctorCredentials warns about required env vars that agents will not have, so an offline doctor
// stays actionable. A value the selected surface supplies without a local export is not a finding.
func (a *App) doctorCredentials(report *DoctorReport, def core.Definition, surfName string) {
	supplies := surfaceSuppliesEnv(a.Reg, def, surfName)
	rk := runtimekit.Config(def)
	envVars := map[string]runtimekit.EnvVarSpec{}
	for k, v := range rk.Defaults.Env {
		envVars[k] = v
	}
	for _, role := range rk.Roles {
		for k, v := range role.Env {
			envVars[k] = v
		}
	}
	var keys []string
	for k := range envVars {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	ghToken := "" // probed once, only when a GitHub token spec needs it
	for _, k := range keys {
		spec := envVars[k]
		if !spec.Required || os.Getenv(k) != "" {
			continue
		}
		if supplies {
			if spec.ProvidedBy != "" {
				continue
			}
			if isGitHubToken(k) {
				if ghToken == "" {
					ghToken = runtimekit.GHAuthToken()
				}
				if ghToken != "" {
					continue
				}
			}
		}
		report.Findings = append(report.Findings, DoctorFinding{
			Level:   "warn",
			Check:   "credentials",
			Message: fmt.Sprintf("required env var %s is not set", k),
			Fix:     fmt.Sprintf("export %s before running against live trackers/surfaces", k),
		})
	}
}

// surfaceSuppliesEnv reports whether the selected surface supplies env values without a local
// export. A surface without the capability, or one that fails to construct, supplies none.
func surfaceSuppliesEnv(reg *core.Registry, def core.Definition, surfName string) bool {
	_, sc := resolveSurfaceConfig(def, surfName)
	surf, err := reg.NewSurface(surfName, sc)
	if err != nil {
		return false
	}
	es, ok := surf.(core.EnvSupplyingSurface)
	return ok && es.SuppliesEnv()
}

func isGitHubToken(key string) bool { return key == "GH_TOKEN" || key == "GITHUB_TOKEN" }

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
