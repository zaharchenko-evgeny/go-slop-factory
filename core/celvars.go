package core

import (
	"maps"
	"reflect"
	"time"
)

func toFactValue(v any) any {
	if v == nil {
		return nil
	}
	rv := reflect.ValueOf(v)
	if (rv.Kind() == reflect.Ptr || rv.Kind() == reflect.Interface || rv.Kind() == reflect.Map) && rv.IsNil() {
		return nil
	}
	if fm, ok := v.(FactMap); ok {
		return fm.ToFactMap()
	}
	return v
}

// StageSinceText is task.stage_since: when the task entered its stage, in RFC 3339, "" when unknown.
func StageSinceText(t TaskFacts) string {
	if t.StageSince.IsZero() {
		return ""
	}
	return t.StageSince.UTC().Format(time.RFC3339Nano)
}

func taskToMap(t TaskFacts) map[string]any {
	fields := t.Fields
	if fields == nil {
		fields = map[string]string{}
	}
	m := make(map[string]any, len(t.Data)+8)
	maps.Copy(m, t.Data)
	m["id"] = t.ID
	m["tracker"] = t.Tracker
	m["title"] = t.Title
	m["stage"] = t.Stage
	m["fields"] = fields
	m["stage_attempts"] = int64(t.StageAttempts)
	m["stage_since"] = StageSinceText(t)
	m["closed"] = t.Closed
	m["url"] = t.URL
	return m
}

func runToMap(r *RunFacts) map[string]any {
	m := map[string]any{
		"active_run_id": "",
		"node":          "",
		"outcome":       "",
		"note":          "",
		"fix_rounds":    int64(0),
		"agent_runs":    int64(0),
		"cost_usd":      float64(0),
	}
	if r == nil {
		return m
	}
	maps.Copy(m, r.Data)
	m["active_run_id"] = r.ActiveRunID
	m["node"] = r.Node
	m["outcome"] = r.Outcome
	m["note"] = r.Note
	m["fix_rounds"] = int64(r.FixRounds)
	m["agent_runs"] = int64(r.AgentRuns)
	m["cost_usd"] = r.CostUSD
	return m
}

func envToMap(e EnvFacts) map[string]any {
	writeRepos := e.WriteRepos
	if writeRepos == nil {
		writeRepos = []string{}
	}
	m := make(map[string]any, len(e.Data)+3)
	maps.Copy(m, e.Data)
	m["name"] = e.Name
	m["write_repo"] = e.WriteRepo
	m["write_repos"] = writeRepos
	return m
}

func eventToMap(ev Event) map[string]any {
	m := map[string]any{
		"node":         "",
		"outcome":      "",
		"action":       "",
		"launch_stage": "",
	}
	maps.Copy(m, ev.Data)
	m["key"] = ev.Key
	m["kind"] = ev.Kind
	m["environment"] = ev.Environment
	return m
}

func buildCELVars(wf *CompiledWorkflow, facts Facts, ev Event, now time.Time) map[string]any {
	extras := facts.Extras
	if extras == nil {
		extras = map[string]any{}
	}

	var ageMin float64
	if !facts.Task.StageSince.IsZero() {
		ageMin = now.Sub(facts.Task.StageSince).Minutes()
	}

	vars := map[string]any{
		"task":              taskToMap(facts.Task),
		"run":               runToMap(facts.Run),
		"env":               envToMap(facts.Env),
		"event":             eventToMap(ev),
		"extras":            extras,
		"stage_age_minutes": ageMin,
	}
	for _, ns := range wf.FactNamespaces {
		vars[ns] = toFactValue(facts.Namespaces[ns])
	}
	for _, fn := range wf.CELVarProviders {
		maps.Copy(vars, fn(wf, facts))
	}
	return vars
}
