package cli

import (
	"flag"
	"fmt"
	"sort"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/internal/embedded"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

func (a *App) skillAgents() map[string]string {
	dirs := map[string]string{}
	for _, name := range runtimekit.ListAgents(a.Reg) {
		ag, ok := runtimekit.LookupAgent(a.Reg, name)
		if !ok {
			continue
		}
		if sdp, ok := ag.(runtimekit.SkillDirProvider); ok && sdp.SkillDir() != "" {
			dirs[name] = sdp.SkillDir()
		}
	}
	return dirs
}

func (a *App) cmdSkills(dir string, args []string) error {
	skillDirs := a.skillAgents()
	supported := make([]string, 0, len(skillDirs))
	for name := range skillDirs {
		supported = append(supported, name)
	}
	sort.Strings(supported)
	if len(args) == 0 || args[0] != "install" {
		return &ExitError{Code: 2, Err: fmt.Errorf("usage: factory skills install --agent <%s> [--dir path]", strings.Join(supported, "|"))}
	}
	defaultAgent := ""
	if len(supported) > 0 {
		defaultAgent = supported[0]
	}
	fs := flag.NewFlagSet("skills install", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	agentName := fs.String("agent", defaultAgent, "target agent harness")
	dest := fs.String("dir", dir, "target directory")
	if err := fs.Parse(args[1:]); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	relDir, ok := skillDirs[*agentName]
	if !ok {
		return fmt.Errorf("install skills: unsupported agent %q (want one of %s)", *agentName, strings.Join(supported, ", "))
	}
	written, err := embedded.InstallSkillsTo(relDir, *dest)
	if err != nil {
		return err
	}
	for _, p := range written {
		fmt.Fprintf(a.Stdout, "installed %s\n", p)
	}
	return nil
}
