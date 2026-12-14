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

// cmdSetup installs the tools a run needs under --root, and its skills when --skills-dir is set.
// Without --role it covers the whole environment, which is what the team setup script asks for, and
// --json prints the bin dirs it installed, which is how that script builds the agent's PATH.
// It runs inside an agent run, so a remote surface never forwards it. A script tool runs in the
// definition dir here, because setup has no workspace; a run installs its tools in its workspace.
func (a *App) cmdSetup(ctx context.Context, dir string, args []string) error {
	fs := flag.NewFlagSet("setup", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	envName := fs.String("env", "", "environment name")
	roleName := fs.String("role", "", "role name")
	agentName := fs.String("agent", "", "agent name")
	root := fs.String("root", "", "tool install root")
	skillsDir := fs.String("skills-dir", "", "skills directory (Air only)")
	offline := fs.Bool("offline", false, "require the tools instead of installing them (network mode none)")
	jsonOut := fs.Bool("json", false, "print the bin dirs as JSON")
	if err := fs.Parse(args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	if *envName == "" || *root == "" {
		return &ExitError{Code: 2, Err: errors.New("usage: factory setup --env ENV --root DIR [--role R] [--agent A] [--skills-dir S] [--offline] [--json]")}
	}
	def, err := plugins.LoadDefinition(dir)
	if err != nil {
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
	tools := runtimekit.ResolveTools(def, *envName, *roleName, agent)
	roles := []string{*roleName}
	if *roleName == "" {
		// Air installs the tools and skills of the whole machine in one call, so take every role.
		tools = runtimekit.EnvTools(def, *envName)
		roles = runtimekit.EnvRoles(def, *envName)
		if len(roles) == 0 {
			roles = []string{""}
		}
	}
	var bins []string
	if *offline {
		if missing := runtimekit.MissingTools(*root, tools); len(missing) > 0 {
			return fmt.Errorf("setup: network mode none and tool %s is missing from this target", strings.Join(missing, ", "))
		}
		bins = runtimekit.BinDirs(*root, tools)
	} else if installed, err := runtimekit.EnsureTools(ctx, *root, tools, def.Dir); err != nil {
		return fmt.Errorf("setup: install tools: %w", err)
	} else {
		bins = installed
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
	if *jsonOut {
		return writeJSON(a.Stdout, setupReport{Environment: *envName, Role: *roleName, Root: *root, Bins: bins})
	}
	return nil
}

// setupReport is what `factory setup --json` prints: the bin dirs a caller puts on PATH, so a
// startup script does not guess the install layout.
type setupReport struct {
	Environment string   `json:"environment"`
	Role        string   `json:"role"`
	Root        string   `json:"root"`
	Bins        []string `json:"bins"`
}
