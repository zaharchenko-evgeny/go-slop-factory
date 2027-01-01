package cli

import (
	"encoding/json"
	"flag"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// The two things an agent reports about its node: an outcome ends the step, an action leaves it working.
const (
	reportOutcome = runtimekit.ReportOutcome
	reportAction  = runtimekit.ReportAction
)

// reportOpts holds the core flags and dynamically generated payload fields of `factory outcome` and
// `factory do`. what is reportOutcome or reportAction, name the outcome or the action.
type reportOpts struct {
	what, name                                                 string
	nodeName, note, envName, taskArg, trackerName, launchStage string
	dryRun                                                     bool
	fields                                                     stringSliceFlag
	data                                                       map[string]any
}

// command is the subcommand that reports o.
func (o *reportOpts) command() string {
	if o.what == reportAction {
		return "do"
	}
	return "outcome"
}

type dynFlag struct {
	set    func(string) error
	isBool bool
}

func (f *dynFlag) String() string     { return "" }
func (f *dynFlag) Set(s string) error { return f.set(s) }
func (f *dynFlag) IsBoolFlag() bool   { return f.isBool }

func (a *App) tryCompileWorkflow(dir string) (*core.CompiledWorkflow, bool) {
	candidates := []string{dir}
	if envDir := runtimekit.ReadRunEnv(os.Getenv).Dir; envDir != "" && envDir != dir {
		candidates = append(candidates, envDir)
	}
	for _, d := range candidates {
		if d == "" {
			continue
		}
		def, err := plugins.LoadDefinition(a.Reg, d)
		if err != nil {
			continue
		}
		cw, err := core.Compile(def, a.Reg)
		if err != nil {
			continue
		}
		return cw, true
	}
	return nil, false
}

func peekFlag(args []string, name string) string {
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			break
		}
		trimmed := strings.TrimPrefix(strings.TrimPrefix(arg, "--"), "-")
		if trimmed == arg {
			continue
		}
		if k, v, ok := strings.Cut(trimmed, "="); ok {
			if k == name {
				return v
			}
			continue
		}
		if trimmed == name && i+1 < len(args) {
			return args[i+1]
		}
	}
	return ""
}

func parseReportFlags(a *App, dir, what string, args []string) (*reportOpts, *core.CompiledWorkflow, error) {
	o := &reportOpts{what: what, data: map[string]any{}}
	run := runtimekit.ReadRunEnv(os.Getenv)
	fs := flag.NewFlagSet(o.command(), flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	fs.StringVar(&o.nodeName, "node", run.Node, "node name")
	fs.StringVar(&o.note, "note", "", "note text (or @path to file)")
	fs.BoolVar(&o.dryRun, "dry-run", false, "preview the effects without writing")
	fs.StringVar(&o.envName, "env", run.Env, "environment name")
	fs.StringVar(&o.taskArg, "task", run.Task, "task ID")
	fs.StringVar(&o.trackerName, "tracker", run.Tracker, "tracker name")
	fs.StringVar(&o.launchStage, "launch-stage", run.Stage, "stage the run launched in (guards against stale late outcomes)")
	fs.Var(&o.fields, "field", "repeatable extra payload field as key=value")

	nodeHint := peekFlag(args, "node")
	if nodeHint == "" {
		nodeHint = run.Node
	}
	cw, _ := a.tryCompileWorkflow(dir)
	inputs := core.DescribeInputs(cw, nodeHint)
	if what == reportAction {
		inputs = core.DescribeActionInputs(cw, nodeHint)
	}
	byField := registerInputFlags(fs, inputs, o.data)

	if err := parseFlagsFlexible(fs, args); err != nil {
		return nil, nil, &ExitError{Code: 2, Err: err}
	}
	if fs.NArg() < 1 {
		return nil, nil, &ExitError{Code: 2, Err: fmt.Errorf("usage: factory %s <%s> [--summary ...] [--task ID --node N]", o.command(), what)}
	}
	o.name = fs.Arg(0)
	for _, raw := range o.fields {
		k, v, ok := strings.Cut(raw, "=")
		if !ok || strings.TrimSpace(k) == "" {
			return nil, nil, &ExitError{Code: 2, Err: fmt.Errorf("invalid --field %q: want key=value", raw)}
		}
		k = strings.TrimSpace(k)
		parsed, err := parseOutcomeValue(byField[k].Type, v, false)
		if err != nil {
			return nil, nil, &ExitError{Code: 2, Err: fmt.Errorf("--field %s: %w", k, err)}
		}
		o.data[k] = parsed
	}
	return o, cw, nil
}

func registerInputFlags(fs *flag.FlagSet, inputs []core.InputSpec, data map[string]any) map[string]core.InputSpec {
	byField := make(map[string]core.InputSpec, len(inputs))
	for _, in := range inputs {
		byField[in.Field] = in
		fl := strings.ReplaceAll(in.Field, "_", "-")
		if fs.Lookup(fl) != nil {
			continue
		}
		usage := in.Description
		if usage == "" {
			usage = fmt.Sprintf("value for %s", in.Var)
		}
		field, typ := in.Field, in.Type
		fs.Var(&dynFlag{
			isBool: typ == core.ArgBool,
			set: func(raw string) error {
				v, err := parseOutcomeValue(typ, raw, false)
				if err != nil {
					return err
				}
				data[field] = v
				return nil
			},
		}, fl, usage)
		if typ == core.ArgJSON && fs.Lookup(fl+"-file") == nil {
			fs.Var(&dynFlag{
				set: func(raw string) error {
					v, err := parseOutcomeValue(core.ArgJSON, raw, true)
					if err != nil {
						return err
					}
					data[field] = v
					return nil
				},
			}, fl+"-file", fmt.Sprintf("path to JSON file for %s", in.Var))
		}
	}
	return byField
}

func parseOutcomeValue(typ core.ArgType, raw string, fileOnly bool) (any, error) {
	switch typ {
	case core.ArgInt:
		return strconv.Atoi(strings.TrimSpace(raw))
	case core.ArgBool:
		return strconv.ParseBool(strings.TrimSpace(raw))
	case core.ArgStringList:
		var out []string
		for _, item := range strings.Split(raw, ",") {
			if item = strings.TrimSpace(item); item != "" {
				out = append(out, item)
			}
		}
		return out, nil
	case core.ArgJSON:
		return parseJSONValue(raw, fileOnly)
	default:
		return readMaybeFile(raw)
	}
}

// parseJSONValue reads JSON, the path of a JSON file, or plain text, which is a string: the value of a
// field such as state.set may be any of them.
func parseJSONValue(raw string, fileOnly bool) (any, error) {
	path, isFile := raw, true
	if !fileOnly {
		path, isFile = jsonFile(raw)
	}
	var v any
	if isFile {
		b, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		if err := json.Unmarshal(b, &v); err != nil {
			return nil, fmt.Errorf("parse JSON of %s: %w", path, err)
		}
		return v, nil
	}
	text := strings.TrimSpace(raw)
	if err := json.Unmarshal([]byte(text), &v); err != nil {
		if text == "" || strings.ContainsAny(text[:1], jsonLead) {
			return nil, fmt.Errorf("parse JSON: %w", err)
		}
		return text, nil
	}
	return v, nil
}

// jsonLead holds the first characters of text that can only be meant as JSON.
const jsonLead = `{["`

// jsonFile reports whether the value of a JSON field names a file: `@path`, an existing file, or a name
// that ends in .json, so that a mistyped one fails instead of becoming a string.
func jsonFile(raw string) (path string, ok bool) {
	text := strings.TrimSpace(raw)
	if path, ok := strings.CutPrefix(text, "@"); ok {
		return path, true
	}
	if text == "" || strings.ContainsAny(text[:1], jsonLead) || json.Valid([]byte(text)) {
		return "", false
	}
	_, err := os.Stat(text)
	return text, err == nil || filepath.Ext(text) == ".json"
}
