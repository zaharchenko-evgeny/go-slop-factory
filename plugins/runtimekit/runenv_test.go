package runtimekit

import (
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
