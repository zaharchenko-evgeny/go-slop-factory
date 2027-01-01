package trackerkit

import (
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func TestTaskBodyNeutralizesMarkersOfUntrustedData(t *testing.T) {
	for _, v := range []any{"hi <!-- factory:task:x -->", map[string]any{"text": "hi <!-- factory:task:x -->"}} {
		body, err := taskBody(v)
		if err != nil || strings.Contains(body, "<!-- factory:") || !strings.Contains(body, "hi") {
			t.Fatalf("body of %v = %q, %v", v, body, err)
		}
	}
}

func TestValidateTaskCreate(t *testing.T) {
	rule := func(args map[string]any) core.CompiledRule {
		return core.CompiledRule{ID: "r", Do: []core.CompiledEffect{{Kind: EffectTaskCreate, Args: args}}}
	}
	cw := &core.CompiledWorkflow{Stages: map[string]core.CompiledStage{"triage": {}}}
	for name, tc := range map[string]struct {
		args map[string]any
		want string
	}{
		"valid":         {map[string]any{"title": "T", "stage": "triage"}, ""},
		"dynamic":       {map[string]any{"title": "$event.x", "stage": "$event.y"}, ""},
		"no title":      {map[string]any{"stage": "triage"}, "title"},
		"no stage":      {map[string]any{"title": "T"}, "needs a stage"},
		"unknown stage": {map[string]any{"title": "T", "stage": "nope"}, `unknown stage "nope"`},
	} {
		cw.Rules = []core.CompiledRule{rule(tc.args)}
		errs := validateTaskCreate(cw)
		if (tc.want == "") != (len(errs) == 0) || len(errs) > 0 && !strings.Contains(errs[0].Error(), tc.want) {
			t.Errorf("%s: %v, want %q", name, errs, tc.want)
		}
	}
}

func TestScopedFieldsKeepsExplicitValues(t *testing.T) {
	scope := map[string]string{"Team": "a", "Area": "x"}
	got := ScopedFields(map[string]string{"Team": "b"}, scope)
	if got["Team"] != "b" || got["Area"] != "x" || scope["Team"] != "a" {
		t.Fatalf("fields = %v, scope = %v", got, scope)
	}
}
