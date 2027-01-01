package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/internal/embedded"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// cmdSetup installs the tools a run needs under --root, and its skills when --skills-dir is set,
// and prints their bin directories, one per line or as {"bin_dirs": [...]} with --json.
// Without --agent it covers the whole environment's tools, and without --role it covers every role's
// skills, so a shared target can start before its agent or role is known; the team's setup.sh asks
// for that.
// It runs inside an agent run, so a remote surface never forwards it. A script tool runs in the
// definition dir here, because setup has no workspace; a run installs its tools in its workspace.
func (a *App) cmdSetup(ctx context.Context, dir string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	envName := fs.String("env", "", "environment name")
	roleName := fs.String("role", "", "role name (skills only)")
	agentName := fs.String("agent", "", "agent name")
	root := fs.String("root", "", "tool install root")
	skillsDir := fs.String("skills-dir", "", "skills directory (Air only)")
	offline := fs.Bool("offline", false, "require the tools instead of installing them (network mode none)")
	fs.BoolVar(&jsonOut, "json", jsonOut, "output JSON")
	if err := fs.Parse(args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	if *envName == "" || *root == "" {
		return &ExitError{Code: 2, Err: errors.New("usage: factory setup --env ENV --root DIR [--role R] [--agent A] [--skills-dir S] [--offline] [--json]")}
	}
	def, err := plugins.LoadDefinition(a.Reg, dir)
	if err != nil {
		return err
	}
	if err := runtimekit.Check(def); err != nil {
		return err
	}
	rk := runtimekit.Config(def)
	if _, ok := def.Factory.Environments[*envName]; !ok {
		return fmt.Errorf("setup: unknown environment %q", *envName)
	}
	if _, ok := rk.Roles[*roleName]; !ok && *roleName != "" {
		return fmt.Errorf("setup: unknown role %q", *roleName)
	}
	var agent runtimekit.Agent
	if *agentName != "" {
		if _, ok := rk.Agents[*agentName]; !ok {
			return fmt.Errorf("setup: unknown agent %q", *agentName)
		}
		agent, _ = runtimekit.LookupAgent(a.Reg, rk.HarnessOf(*agentName))
	}
	tools := runtimekit.EnvTools(def, *envName)
	if *agentName != "" {
		tools = runtimekit.ResolveTools(def, *envName, *agentName, agent)
	}
	roles := []string{*roleName}
	if *roleName == "" {
		// Air installs the skills of the whole machine in one call, so take every role.
		roles = runtimekit.EnvRoles(def, *envName)
		if len(roles) == 0 {
			roles = []string{""}
		}
	}
	if *offline {
		if missing := runtimekit.MissingTools(*root, tools); len(missing) > 0 {
			return fmt.Errorf("setup: network mode none and tool %s is missing from this target", strings.Join(missing, ", "))
		}
	}
	// Offline, every tool has its marker by now, so this only lists the bin directories.
	binDirs, err := runtimekit.EnsureTools(ctx, *root, tools, def.Dir)
	if err != nil {
		return fmt.Errorf("setup: install tools: %w", err)
	}
	if *skillsDir != "" {
		files, err := embedded.SkillFiles()
		if err != nil {
			return err
		}
		for _, r := range roles {
			if _, err := runtimekit.MaterializeSkills(def, r, "", *skillsDir, files); err != nil {
				return fmt.Errorf("setup: materialize skills: %w", err)
			}
		}
	}
	if jsonOut {
		return writeJSON(a.Stdout, map[string][]string{"bin_dirs": binDirs})
	}
	for _, d := range binDirs {
		fmt.Fprintln(a.Stdout, d)
	}
	return nil
}
