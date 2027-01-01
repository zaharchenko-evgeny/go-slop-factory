package runtimekit

import (
	"maps"
	"testing"
)

func TestRunEnvRoundTrip(t *testing.T) {
	want := RunEnv{Dir: "/def", Surface: "local", Env: "main", Tracker: "issues", Task: "42", Node: "dev", Stage: "ready",
		RunID: "run-1", Branch: "factory/42", SkillsDir: "/skills", AskSocket: "/ask.sock", Event: `{"kind":"webhook"}`, WorkDir: "/work/app", Checkout: "container"}
	env := map[string]string{}
	want.Apply(env)
	if len(env) != 14 || env[EnvTask] != "42" || env[EnvBranch] != "factory/42" {
		t.Fatalf("Apply = %v", env)
	}
	if got := ReadRunEnv(func(k string) string { return env[k] }); got != want {
		t.Fatalf("ReadRunEnv = %+v, want %+v", got, want)
	}
}

func TestRunEnvApplyKeepsUnsetVariables(t *testing.T) {
	env := map[string]string{EnvTask: "7", "OTHER": "x"}
	before := maps.Clone(env)
	RunEnv{Node: "dev"}.Apply(env)
	before[EnvNode] = "dev"
	if !maps.Equal(env, before) {
		t.Fatalf("Apply = %v, want %v", env, before)
	}
}
