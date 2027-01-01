package cli

import (
	"errors"
	"flag"
	"fmt"
	"maps"
	"slices"
	"strings"
	"text/tabwriter"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
)

// ValidateFinding is one blocking error of the static validation, with the usual fix.
type ValidateFinding struct {
	Check   string `json:"check"` // "definition", "compile" or "plugins"
	Message string `json:"message"`
	Fix     string `json:"fix"`
}

// SurfaceReport is the validation of one definition on one surface.
type SurfaceReport struct {
	Surface    string            `json:"surface"`
	OK         bool              `json:"ok"`
	Errors     []ValidateFinding `json:"errors"`
	Placements []core.Placement  `json:"placements"`
}

// ValidateReport is the result of `factory validate`. Errors holds failures to load or compile the
// definition; Surfaces holds one report per validated surface.
type ValidateReport struct {
	Factory  string            `json:"factory"`
	OK       bool              `json:"ok"`
	Errors   []ValidateFinding `json:"errors"`
	Surfaces []SurfaceReport   `json:"surfaces"`
}

// checkDefinition loads and compiles the definition in dir. It reads no credentials and makes no network call.
func (a *App) checkDefinition(dir string) (core.Definition, *core.CompiledWorkflow, []ValidateFinding) {
	def, err := plugins.LoadDefinition(a.Reg, dir)
	if err != nil {
		return def, nil, []ValidateFinding{{Check: "definition", Message: err.Error(), Fix: "fix syntax or required fields in factory.yaml / workflow.yaml"}}
	}
	cw, err := core.Compile(def, a.Reg)
	if err != nil {
		return def, nil, []ValidateFinding{{Check: "compile", Message: err.Error(), Fix: "fix the invalid stage, node, event kind, or CEL expression in workflow.yaml"}}
	}
	return def, cw, nil
}

// checkSurface validates a compiled definition against one surface and places its triggers.
func (a *App) checkSurface(cw *core.CompiledWorkflow, surfName string) SurfaceReport {
	placements, errs := core.ValidateWithPlacement(cw, a.Reg, surfName)
	rep := SurfaceReport{Surface: surfName, OK: len(errs) == 0, Errors: []ValidateFinding{}, Placements: placements}
	for _, e := range errs {
		rep.Errors = append(rep.Errors, ValidateFinding{Check: "plugins", Message: e.Error(),
			Fix: "register the missing plugin, or align factory.yaml/workflow.yaml with the triggers and isolation caps the surface supports"})
	}
	return rep
}

// errorOf joins the messages of a surface report into one error, or nil when it passed.
func (r SurfaceReport) errorOf() error {
	var errs []error
	for _, f := range r.Errors {
		errs = append(errs, errors.New(f.Message))
	}
	return errors.Join(errs...)
}

// surfaceNames lists the surfaces to validate: all configured ones, or the effective one.
func surfaceNames(def core.Definition, override string, all bool) []string {
	if all && len(def.Factory.Surfaces) > 0 {
		return slices.Sorted(maps.Keys(def.Factory.Surfaces))
	}
	name, _ := resolveSurfaceConfig(def, override)
	return []string{name}
}

// cmdValidate checks a definition without credentials or network: load, compile, registry checks, placement.
func (a *App) cmdValidate(dir, surfaceOverride string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("validate", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	surface := fs.String("surface", surfaceOverride, "surface to validate (default: the configured surface)")
	all := fs.Bool("all-surfaces", false, "validate every configured surface")
	fs.BoolVar(&jsonOut, "json", jsonOut, "output JSON")
	if err := fs.Parse(args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	rep := ValidateReport{OK: true, Errors: []ValidateFinding{}, Surfaces: []SurfaceReport{}}
	def, cw, errs := a.checkDefinition(dir)
	if len(errs) == 0 {
		if verr := a.checkEngineVersion(def); verr != nil {
			errs = append(errs, ValidateFinding{Check: "version", Message: verr.Error(),
				Fix: "install the pinned engine, change engine.version, or set FACTORY_ALLOW_VERSION_MISMATCH=1"})
		}
	}
	rep.Factory, rep.Errors, rep.OK = def.Factory.Name, append(rep.Errors, errs...), len(errs) == 0
	if cw != nil {
		for _, name := range surfaceNames(def, *surface, *all) {
			sr := a.checkSurface(cw, name)
			rep.Surfaces = append(rep.Surfaces, sr)
			rep.OK = rep.OK && sr.OK
		}
	}
	if jsonOut {
		if err := writeJSON(a.Stdout, rep); err != nil {
			return err
		}
	} else {
		a.printValidate(rep)
	}
	if !rep.OK {
		return &ExitError{Code: 1, Err: errors.New("validation failed")}
	}
	return nil
}

func (a *App) printValidate(rep ValidateReport) {
	status := "OK"
	if !rep.OK {
		status = "FAIL"
	}
	fmt.Fprintf(a.Stdout, "validate: %s (factory=%s)\n", status, rep.Factory)
	for _, f := range rep.Errors {
		fmt.Fprintf(a.Stdout, "  error [%s]: %s\n    fix: %s\n", f.Check, f.Message, f.Fix)
	}
	for _, s := range rep.Surfaces {
		fmt.Fprintf(a.Stdout, "\nsurface %s: %s\n", s.Surface, map[bool]string{true: "OK", false: "FAIL"}[s.OK])
		for _, f := range s.Errors {
			fmt.Fprintf(a.Stdout, "  error [%s]: %s\n", f.Check, f.Message)
		}
		if len(s.Placements) == 0 {
			continue
		}
		tw := tabwriter.NewWriter(a.Stdout, 2, 4, 2, ' ', 0)
		fmt.Fprintln(tw, "  NODE\tENV\tPART\tKIND\tVERDICT\tDETAIL")
		for _, g := range groupPlacements(s.Placements) {
			fmt.Fprintf(tw, "  %s\t%s\t%s\t%s\t%s\t%s\n", g.Node, envLabel(g.envs), g.Part, g.Kind, g.Verdict, g.Detail)
		}
		_ = tw.Flush()
	}
}

type placementGroup struct {
	core.Placement
	envs []string
}

// groupPlacements merges the rows of one node, part and kind that differ only by environment.
func groupPlacements(ps []core.Placement) []placementGroup {
	var out []placementGroup
	idx := map[core.Placement]int{}
	for _, p := range ps {
		env := p.Environment
		p.Environment = ""
		i, ok := idx[p]
		if !ok {
			i = len(out)
			idx[p] = i
			out = append(out, placementGroup{Placement: p})
		}
		if env != "" {
			out[i].envs = append(out[i].envs, env)
		}
	}
	return out
}

func envLabel(envs []string) string {
	if len(envs) > 3 {
		return fmt.Sprintf("%d environments", len(envs))
	}
	return strings.Join(envs, ",")
}
