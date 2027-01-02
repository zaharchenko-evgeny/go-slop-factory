package cli

import (
	"context"
	"errors"
	"fmt"
	"maps"
	"os"
	"strconv"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// Placement says where a command runs.
type Placement int

const (
	// PlaceLaptop runs here, from the local definition.
	PlaceLaptop Placement = iota
	// PlaceState runs where the state lives (journal, task locks, executor, logs). A surface that
	// implements runtimekit.RemoteSurface forwards it there.
	PlaceState
	// PlaceAgent runs inside an agent run and is never forwarded.
	PlaceAgent
)

func (p Placement) String() string {
	switch p {
	case PlaceLaptop:
		return "laptop"
	case PlaceState:
		return "state"
	case PlaceAgent:
		return "agent"
	}
	return fmt.Sprintf("placement(%d)", int(p))
}

// invocation is one parsed command line: the resolved global flags and the subcommand arguments.
type invocation struct {
	dir, surface string
	factory      string // -F; only `overview` and `watch` read it, as a filter
	args         []string
	json         bool
}

// command is one top-level command. Dispatch reads this table, so a command cannot exist without a placement.
type command struct {
	run   func(a *App, ctx context.Context, c invocation) error
	place func(a *App, args []string) Placement
}

func at(p Placement) func(*App, []string) Placement {
	return func(*App, []string) Placement { return p }
}

func laptopCmd(run func(*App, context.Context, invocation) error) command {
	return command{run: run, place: at(PlaceLaptop)}
}

func stateCmd(run func(*App, context.Context, invocation) error) command {
	return command{run: run, place: at(PlaceState)}
}

func agentCmd(run func(*App, context.Context, invocation) error) command {
	return command{run: run, place: at(PlaceAgent)}
}

func helpCmd(a *App, _ context.Context, _ invocation) error {
	a.printUsage()
	return nil
}

// commands is the single source of truth for the top-level commands. Aliases are separate entries.
func commands() map[string]command {
	all := map[string]command{}
	for _, group := range []map[string]command{laptopCommands(), stateCommands(), agentCommands()} {
		maps.Copy(all, group)
	}
	return all
}

func laptopCommands() map[string]command {
	return map[string]command{
		"help":   laptopCmd(helpCmd),
		"-h":     laptopCmd(helpCmd),
		"--help": laptopCmd(helpCmd),
		"plugins": laptopCmd(func(a *App, _ context.Context, c invocation) error {
			return a.cmdPlugins(c.args, c.json)
		}),
		"version": laptopCmd(func(a *App, _ context.Context, c invocation) error {
			return a.cmdVersion(c.args, c.json)
		}),
		"init": laptopCmd(func(a *App, _ context.Context, c invocation) error {
			return a.cmdInit(c.dir, c.args)
		}),
		"skills": laptopCmd(func(a *App, _ context.Context, c invocation) error {
			return a.cmdSkills(c.dir, c.args)
		}),
		"registry": laptopCmd(func(a *App, _ context.Context, c invocation) error {
			return a.cmdRegistry(c.args, c.json)
		}),
		"describe": laptopCmd(func(a *App, _ context.Context, c invocation) error {
			return a.cmdDescribe(c.dir, c.surface, c.args, c.json)
		}),
		"validate": laptopCmd(func(a *App, _ context.Context, c invocation) error {
			return a.cmdValidate(c.dir, c.surface, c.args, c.json)
		}),
		"doctor": laptopCmd(func(a *App, ctx context.Context, c invocation) error {
			return a.cmdDoctor(ctx, c.dir, c.surface, c.args, c.json)
		}),
		"deploy": laptopCmd(func(a *App, ctx context.Context, c invocation) error {
			return a.cmdDeploy(ctx, c.dir, c.surface, c.args, c.json)
		}),
		"undeploy": laptopCmd(func(a *App, ctx context.Context, c invocation) error {
			return a.cmdUndeploy(ctx, c.dir, c.surface, c.args, c.json)
		}),
		"start": laptopCmd(func(a *App, ctx context.Context, c invocation) error {
			return a.cmdStart(ctx, c.dir, c.surface, c.args, c.json)
		}),
		"stop": laptopCmd(func(a *App, ctx context.Context, c invocation) error {
			return a.cmdStop(ctx, c.dir, c.surface, c.args, c.json)
		}),
		"status": laptopCmd(func(a *App, ctx context.Context, c invocation) error {
			return a.cmdStatus(ctx, c.dir, c.surface, c.json)
		}),
		"overview": laptopCmd(func(a *App, ctx context.Context, c invocation) error {
			return a.cmdOverview(ctx, c.dir, c.surface, c.factory, c.args, c.json)
		}),
		"watch": laptopCmd((*App).cmdWatch),
		"eval": laptopCmd(func(a *App, ctx context.Context, c invocation) error {
			return a.cmdEval(ctx, c.dir, c.args, c.json)
		}),
		// The HTTP server reads the state dir on this machine; only the static export is a state command.
		"ui": {
			run: func(a *App, ctx context.Context, c invocation) error { return a.cmdUI(ctx, c.dir, c.surface, c.args) },
			place: func(_ *App, args []string) Placement {
				if peekFlag(args, "export") != "" {
					return PlaceState
				}
				return PlaceLaptop
			},
		},
	}
}

func stateCommands() map[string]command {
	tick := func(a *App, ctx context.Context, c invocation) error {
		return a.cmdTick(ctx, c.dir, c.surface, c.args, c.json)
	}
	return map[string]command{
		"task": {
			run: func(a *App, ctx context.Context, c invocation) error {
				return a.cmdTask(ctx, c.dir, c.surface, c.args, c.json)
			},
			// `task open` and `handback` lease a checkout on this machine, so a surface with remote state
			// refuses them; `task reply` needs the token of the person for a hosted tracker, and forwards
			// itself for the others; a missing subcommand is a usage error.
			place: func(_ *App, args []string) Placement {
				if len(args) == 0 || args[0] == "open" || args[0] == "handback" || args[0] == "reply" {
					return PlaceLaptop
				}
				return PlaceState
			},
		},
		"run": stateCmd(func(a *App, ctx context.Context, c invocation) error {
			return a.cmdRun(ctx, c.dir, c.surface, c.args, c.json)
		}),
		"trigger": {
			run: func(a *App, ctx context.Context, c invocation) error {
				return a.cmdTrigger(ctx, c.dir, c.surface, c.args, c.json)
			},
			// With a receiver URL the command is an HTTP client and runs here; otherwise the local engine
			// decides, which needs the state.
			place: func(_ *App, args []string) Placement {
				if peekFlag(args, "url") != "" || (!boolFlag(args, "local") && os.Getenv("FACTORY_WEBHOOK_URL") != "") {
					return PlaceLaptop
				}
				return PlaceState
			},
		},
		"tick": stateCmd(tick),
		"reconcile": stateCmd(func(a *App, ctx context.Context, c invocation) error {
			c.args = append([]string{"--all"}, c.args...)
			return tick(a, ctx, c)
		}),
		"halt": stateCmd(func(a *App, ctx context.Context, c invocation) error {
			return a.cmdHalt(ctx, c.dir, c.surface, c.args, c.json)
		}),
		"resume": stateCmd(func(a *App, ctx context.Context, c invocation) error {
			return a.cmdResume(ctx, c.dir, c.surface, c.json)
		}),
		"outcome": reportCmd(reportOutcome),
		"do":      reportCmd(reportAction),
		"replay": stateCmd(func(a *App, ctx context.Context, c invocation) error {
			return a.cmdReplay(ctx, c.dir, c.args, c.json)
		}),
		"analyze": stateCmd(func(a *App, ctx context.Context, c invocation) error {
			return a.cmdAnalyze(ctx, c.dir, c.args, c.json)
		}),
		"logs": stateCmd(func(a *App, ctx context.Context, c invocation) error {
			return a.cmdLogs(ctx, c.dir, c.args)
		}),
		"trace": stateCmd(func(a *App, ctx context.Context, c invocation) error {
			return a.cmdTrace(ctx, c.dir, c.args, c.json)
		}),
		"tui": {
			run: func(a *App, ctx context.Context, c invocation) error {
				return a.cmdTUI(ctx, c.dir, c.surface, c.args)
			},
			// The dashboard needs a terminal; without one it fails the same way wherever it runs.
			place: func(a *App, _ []string) Placement {
				if isInteractiveTTY(a.Stdin, a.Stdout) {
					return PlaceState
				}
				return PlaceLaptop
			},
		},
	}
}

// reportCmd is `factory outcome` or `factory do`. Inside a run the agent applies what it reports itself;
// outside one the state host submits it.
func reportCmd(what string) command {
	return command{
		run: func(a *App, ctx context.Context, c invocation) error {
			return a.cmdReport(ctx, c.dir, c.surface, what, c.args, c.json)
		},
		place: func(_ *App, _ []string) Placement {
			if os.Getenv("FACTORY_RUN_ID") != "" {
				return PlaceAgent
			}
			return PlaceState
		},
	}
}

func agentCommands() map[string]command {
	return map[string]command{
		"begin": agentCmd(func(a *App, ctx context.Context, c invocation) error {
			return a.cmdBegin(ctx, c.dir, c.surface, c.args)
		}),
		"script": agentCmd(func(a *App, ctx context.Context, c invocation) error {
			return a.cmdScript(ctx, c.dir, c.surface, c.args)
		}),
		"ask": agentCmd(func(a *App, ctx context.Context, c invocation) error {
			return a.cmdAsk(ctx, c.dir, c.surface, c.args)
		}),
		// The container executors run it in the target; people and agents do not.
		"relay": agentCmd(func(a *App, ctx context.Context, c invocation) error {
			if len(c.args) != 1 {
				return &ExitError{Code: 2, Err: errors.New("usage: factory relay <socket>")}
			}
			return runtimekit.RunRelay(ctx, c.args[0], a.Stdin, a.Stdout)
		}),
		// With --operator it is the agent a person talks to, which also runs here.
		"mcp": agentCmd((*App).cmdMCP),
		"setup": agentCmd(func(a *App, ctx context.Context, c invocation) error {
			return a.cmdSetup(ctx, c.dir, c.args, c.json)
		}),
	}
}

// boolFlag reports whether args switch the boolean flag name on: --name, -name, --name=true.
func boolFlag(args []string, name string) bool {
	for _, arg := range args {
		if arg == "--" {
			return false
		}
		trimmed := strings.TrimPrefix(strings.TrimPrefix(arg, "--"), "-")
		if trimmed == arg {
			continue
		}
		k, v, hasValue := strings.Cut(trimmed, "=")
		if k != name {
			continue
		}
		if !hasValue {
			return true
		}
		on, err := strconv.ParseBool(v)
		return err != nil || on
	}
	return false
}
