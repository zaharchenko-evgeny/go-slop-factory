package orchestratorkit

import (
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// TestEffectSigIgnoresProbeNonce guards the drive's "the same effects again" check: mirror_stage
// keys off its deciding event, so two probes of an unchanged stage decide the same effect under
// different keys and the drive must still see one signature (otherwise it spins to maxIterations).
func TestEffectSigIgnoresProbeNonce(t *testing.T) {
	probe := func(nonce, stage string) []core.Effect {
		return []core.Effect{
			{
				Key:    "pr.mirror_stage:pr:issues:11:local-fix:probe:stage.changed:engine:issues:11:local-fix:" + nonce,
				Kind:   "pr.mirror_stage",
				Target: core.Ref{Kind: "pr", Tracker: "issues", ID: "11"},
				Args:   map[string]any{"value": stage},
			},
			{
				Key:    "run.start:engine:issues:11:review",
				Kind:   "run.start",
				Target: core.Ref{Kind: "env", ID: "engine"},
				Args:   map[string]any{"node": "review"},
			},
		}
	}
	if effectSig(probe("16", "local-fix")) != effectSig(probe("17", "local-fix")) {
		t.Fatalf("signature moved with the probe nonce: %q vs %q", effectSig(probe("16", "local-fix")), effectSig(probe("17", "local-fix")))
	}
	if effectSig(probe("16", "local-fix")) == effectSig(probe("16", "needs-review")) {
		t.Fatal("signature ignored a changed effect argument")
	}
}
