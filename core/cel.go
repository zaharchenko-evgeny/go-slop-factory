package core

import (
	"fmt"
	"maps"
	"strings"

	"cel.dev/cel-go/cel"
	celast "cel.dev/cel-go/common/ast"
)

// newCELEnv constructs the typed CEL environment from core vars plus plugin-registered namespaces and options.
func newCELEnv(reg *Registry) (*cel.Env, error) {
	opts := []cel.EnvOption{
		cel.Variable("task", cel.MapType(cel.StringType, cel.DynType)),
		cel.Variable("run", cel.DynType),
		cel.Variable("env", cel.MapType(cel.StringType, cel.DynType)),
		cel.Variable("event", cel.MapType(cel.StringType, cel.DynType)),
		cel.Variable("extras", cel.MapType(cel.StringType, cel.DynType)),
		cel.Variable("stage_age_minutes", cel.DoubleType),
	}
	if reg != nil {
		for _, ns := range reg.factNamespaces() {
			opts = append(opts, cel.Variable(ns, cel.DynType))
		}
		opts = append(opts, reg.celOptions()...)
	}
	return cel.NewEnv(opts...)
}

// compileCEL compiles a boolean expression; an empty one yields a nil program. It also reports
// whether the expression reads the `run` variable.
func compileCEL(celEnv *cel.Env, expr string) (cel.Program, bool, error) {
	if strings.TrimSpace(expr) == "" {
		return nil, false, nil
	}
	ast, iss := celEnv.Compile(expr)
	if iss != nil && iss.Err() != nil {
		return nil, false, fmt.Errorf("compile CEL %q: %w", expr, iss.Err())
	}
	if ast.OutputType() != cel.BoolType && ast.OutputType() != cel.DynType {
		return nil, false, fmt.Errorf("CEL %q must return bool, got %s", expr, ast.OutputType())
	}
	prg, err := celEnv.Program(ast)
	if err != nil {
		return nil, false, fmt.Errorf("build CEL program %q: %w", expr, err)
	}
	return prg, exprUsesIdent(ast.NativeRep().Expr(), "run", nil), nil
}

// exprUsesIdent reports whether e reads the variable name outside a comprehension that shadows it.
func exprUsesIdent(e celast.Expr, name string, shadowed map[string]bool) bool {
	if e == nil {
		return false
	}
	switch e.Kind() {
	case celast.IdentKind:
		ident := e.AsIdent()
		return ident == name && !shadowed[ident]
	case celast.ComprehensionKind:
		return comprehensionUsesIdent(e.AsComprehension(), name, shadowed)
	}
	for _, child := range exprChildren(e) {
		if exprUsesIdent(child, name, shadowed) {
			return true
		}
	}
	return false
}

// exprChildren lists the sub-expressions of every kind except identifiers and comprehensions.
func exprChildren(e celast.Expr) []celast.Expr {
	switch e.Kind() {
	case celast.SelectKind:
		return []celast.Expr{e.AsSelect().Operand()}
	case celast.CallKind:
		call := e.AsCall()
		var out []celast.Expr
		if call.IsMemberFunction() {
			out = append(out, call.Target())
		}
		return append(out, call.Args()...)
	case celast.ListKind:
		return e.AsList().Elements()
	case celast.MapKind:
		var out []celast.Expr
		for _, entry := range e.AsMap().Entries() {
			me := entry.AsMapEntry()
			out = append(out, me.Key(), me.Value())
		}
		return out
	case celast.StructKind:
		var out []celast.Expr
		for _, entry := range e.AsStruct().Fields() {
			out = append(out, entry.AsStructField().Value())
		}
		return out
	}
	return nil
}

func comprehensionUsesIdent(comp celast.ComprehensionExpr, name string, shadowed map[string]bool) bool {
	if exprUsesIdent(comp.IterRange(), name, shadowed) || exprUsesIdent(comp.AccuInit(), name, shadowed) {
		return true
	}
	inner := maps.Clone(shadowed)
	if inner == nil {
		inner = map[string]bool{}
	}
	vars := []string{comp.IterVar(), comp.AccuVar()}
	if comp.HasIterVar2() {
		vars = append(vars, comp.IterVar2())
	}
	for _, v := range vars {
		if v != "" {
			inner[v] = true
		}
	}
	return exprUsesIdent(comp.LoopCondition(), name, inner) ||
		exprUsesIdent(comp.LoopStep(), name, inner) ||
		exprUsesIdent(comp.Result(), name, inner)
}
