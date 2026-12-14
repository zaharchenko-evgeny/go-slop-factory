package orchestratorkit

import (
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// TestFollowupReusesTheLastRunInputs keeps a follow-up on the inputs its run started with: the
// trusted definition the run may have moved past is not read again, and an explicit node or agent
// still resolves fresh.
func TestFollowupReusesTheLastRunInputs(t *testing.T) {
	defDir := t.TempDir()
	started := runtimekit.Resolved{
		Node: "dev", Agent: "dev", Harness: "recording", Environment: "main", Hash: "started",
		Tools: []runtimekit.Tool{{Name: "basetool"}},
	}
	ex := &recordingExecutor{}
	reg := core.NewRegistry()
	if err := reg.Register(runtimekit.Plugin()); err != nil {
		t.Fatal(err)
	}
	runtimekit.RegisterAgent(reg, recordingAgent{})
	def := core.Definition{Dir: defDir, Factory: runtimekit.Set(core.FactoryConfig{Name: "team", Environments: map[string]core.EnvironmentSpec{
		"main": {},
	}}, runtimekit.Declared{
		Roles:  map[string]runtimekit.RoleSpec{"dev": {}},
		Agents: map[string]runtimekit.AgentSpec{"dev": {Role: "dev", Harness: "recording"}},
	})}
	d := &driver{def: def, ex: ex, exName: ex.Name(), s: &Runtime{reg: reg}, wm: common.ManagerFor(t.TempDir(), "")}
	tw := &taskWorkContext{
		d: d, envName: "main",
		latest: &runtimekit.RunRecord{Environment: "main", Node: "dev", Recovery: &runtimekit.RunRecovery{Resolved: &started}},
	}

	ag, err := tw.resolveFollowupAgent(t.Context(), runtimekit.FollowupOpts{})
	if err != nil {
		t.Fatalf("a follow-up of the last run must not reread the definition: %v", err)
	}
	if ag.resolved.Hash != started.Hash || ag.nodeName != "dev" || ag.resolved.Agent != "dev" {
		t.Fatalf("follow-up resolved %+v as %q", ag.resolved, ag.nodeName)
	}
	if len(ag.resolved.Tools) != 1 || ag.resolved.Tools[0].Dir != defDir {
		t.Fatalf("follow-up tools = %+v, want the definition dir %q", ag.resolved.Tools, defDir)
	}

	// A node named by the caller is resolved against the definition as it is now.
	if _, err := tw.resolveFollowupAgent(t.Context(), runtimekit.FollowupOpts{Node: "review"}); err == nil || !strings.Contains(err.Error(), "unknown node") {
		t.Fatalf("explicit node: %v", err)
	}
}

func TestFollowupReportCarriesTheFinalMessage(t *testing.T) {
	piStream := strings.Join([]string{
		`{"type":"message_end","message":{"role":"user","content":"re-review the fix"}}`,
		`{"type":"message_end","message":{"role":"assistant","content":[{"type":"thinking","thinking":"hmm"},{"type":"text","text":"**Verdict: changes.** B1(c) is not fixed."}]}}`,
		`{"type":"turn_end","message":{"role":"assistant","content":[{"type":"text","text":"**Verdict: changes.** B1(c) is not fixed."}]}}`,
	}, "\n")

	for name, tc := range map[string]struct {
		stdout string
		want   string
	}{
		"pi json stream": {piStream, "**Verdict: changes.** B1(c) is not fixed."},
		"plain text":     {"findings: the probe key collides\n", "findings: the probe key collides"},
		"json without text": {
			`{"type":"agent_settled","aborted":false}`,
			"",
		},
		"empty stdout": {"", ""},
	} {
		t.Run(name, func(t *testing.T) {
			rep := followupReport("local-review", "changes", "", tc.stdout)
			if rep.Node != "local-review" || rep.Outcome != "changes" {
				t.Fatalf("report: %+v", rep)
			}
			if rep.Note != tc.want || rep.DataString("summary") != tc.want {
				t.Fatalf("note=%q summary=%q, want %q", rep.Note, rep.DataString("summary"), tc.want)
			}
		})
	}
}

func TestFollowupReportKeepsAnExplicitNote(t *testing.T) {
	rep := followupReport("local-review", "changes", "  explicit findings  ", "ignored stdout")
	if rep.Note != "explicit findings" || rep.DataString("summary") != "explicit findings" {
		t.Fatalf("note=%q summary=%q", rep.Note, rep.DataString("summary"))
	}
}
