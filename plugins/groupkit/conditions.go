package groupkit

import (
	"fmt"
	"maps"
	"slices"

	"cel.dev/cel-go/cel"
	"cel.dev/cel-go/common"
	"cel.dev/cel-go/common/ast"
	"cel.dev/cel-go/common/operators"
	"cel.dev/cel-go/common/types"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

// The conditions about a group, each with the name of the group as a literal.
const (
	condApproved       = "approvedBy"
	condApprovedPerson = "approvedByPerson"
	condAnswered       = "answeredBy"
)

var conditions = []string{condApproved, condApprovedPerson, condAnswered}

// Plugin registers the groups section, its conditions and what lets people finish a step.
func Plugin() core.Plugin { return plugin{} }

type plugin struct{}

func (plugin) Name() string { return Section }

func (plugin) Register(r *core.Registry) error {
	r.RegisterDomain(core.Domain{
		Name: Section, Sections: []string{Section}, Validate: validate, CELVars: celVars,
		Node: hearComments, RunKey: heardKey, Effects: effectSpecs(), FactNamespaces: []string{FactPeople}, Extension: extension,
		CELOptions: []cel.EnvOption{
			cel.Variable(Section, cel.MapType(cel.StringType, cel.MapType(cel.StringType, cel.BoolType))),
			cel.Macros(macros(func(string, string) {})...),
		},
	})
	return nil
}

// macros turn approvedBy("x") into groups["x"]["approvedBy"] and tell found about each use.
func macros(found func(cond, group string)) []cel.Macro {
	out := make([]cel.Macro, 0, len(conditions))
	for _, cond := range conditions {
		out = append(out, cel.GlobalMacro(cond, 1, func(eh cel.MacroExprFactory, _ ast.Expr, args []ast.Expr) (ast.Expr, *common.Error) {
			if args[0].Kind() != ast.LiteralKind || args[0].AsLiteral().Type() != types.StringType {
				return nil, eh.NewError(args[0].ID(), cond+` needs the name of a group, such as `+cond+`("owners")`)
			}
			found(cond, string(args[0].AsLiteral().(types.String)))
			return eh.NewCall(operators.Index, eh.NewCall(operators.Index, eh.NewIdent(Section), args[0]), eh.NewLiteral(types.String(cond))), nil
		}))
	}
	return out
}

func celVars(cw *core.CompiledWorkflow, facts core.Facts) map[string]any {
	out := map[string]map[string]bool{}
	if cw != nil {
		groups, _ := Of(cw.Definition.Factory) // a section that does not parse fails validation and every condition
		code := cw.Definition.Factory.Environments[facts.Env.Name].VCS
		for name, g := range groups {
			g = g.For(facts.Task)
			pr := vcs.PRFromFacts(facts)
			out[name] = map[string]bool{
				condApproved:       g.approved(code, pr, true),
				condApprovedPerson: g.approved(code, pr, false),
				condAnswered:       g.answered(facts.Task),
			}
		}
	}
	return map[string]any{Section: out}
}

// approved reports whether a member approved the current commit and no member asks for changes to it.
// The last verdict of each member counts.
func (g Group) approved(provider string, pr *vcs.PRFacts, agents bool) bool {
	if pr == nil || pr.Head == "" {
		return false
	}
	last := map[string]string{}
	for _, r := range pr.Reviews {
		if r.Head != pr.Head || r.Verdict != "approve" && r.Verdict != "request_changes" {
			continue
		}
		switch {
		case r.Agent != "" && agents && slices.Contains(g.Agents, r.Agent):
			last["agent "+r.Agent] = r.Verdict
		case !r.IsBot && g.HasPerson(provider, r.Author, r.Outsider):
			last["person "+r.Author] = r.Verdict
		}
	}
	verdicts := slices.Collect(maps.Values(last))
	return slices.Contains(verdicts, "approve") && !slices.Contains(verdicts, "request_changes")
}

// answered reports whether a person of the group commented since the task entered its stage. While the
// tracker does not say when that was, nobody has.
func (g Group) answered(task core.TaskFacts) bool {
	return !task.StageSince.IsZero() && slices.ContainsFunc(trackerkit.Comments(task), func(c trackerkit.Comment) bool {
		return !c.IsBot && c.CreatedAt.After(task.StageSince) && g.HasPerson(task.Tracker, c.Author, c.Outsider)
	})
}

// checkConditions reports a condition that names a group which does not exist or can never fulfil it.
func checkConditions(cw *core.CompiledWorkflow, groups map[string]Group) []error {
	var errs []error
	check := func(where, src string) {
		env, err := cel.NewCustomEnv(cel.Macros(cel.StandardMacros...), cel.Macros(macros(func(cond, group string) {
			g, ok := groups[group]
			switch {
			case !ok:
				errs = append(errs, fmt.Errorf("%s: %s names the unknown group %q", where, cond, group))
			case g.People == nil && cond != condApproved:
				errs = append(errs, fmt.Errorf("%s: %s needs people in the group %q", where, cond, group))
			}
		})...))
		if err != nil {
			errs = append(errs, err)
			return
		}
		env.Parse(src) // Compile has accepted it already
	}
	for _, r := range cw.Rules {
		check("rule "+r.ID, r.WhenSource)
	}
	for _, name := range slices.Sorted(maps.Keys(cw.Stages)) {
		s := cw.Stages[name]
		check("stage "+name, s.WaitSource)
		check("stage "+name, s.EvidenceSource)
		check("stage "+name, s.PausedSource)
	}
	return errs
}
