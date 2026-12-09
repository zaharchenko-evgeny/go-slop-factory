package evalkit

import (
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func TestEvaluatorsDecodesSection(t *testing.T) {
	def := core.Definition{Factory: core.FactoryConfig{Config: map[string]any{SectionEvaluators: map[string]any{
		"harbor": map[string]any{"adapter": "harbor", "enabled": true, "suite": "s1", "dataset": "d"},
		"bare":   map[string]any{"adapter": "x"},
	}}}}
	got, err := Evaluators(def)
	if err != nil {
		t.Fatal(err)
	}
	h := got["harbor"]
	if h.Adapter != "harbor" || !h.Enabled || h.Suite != "s1" || h.Config["dataset"] != "d" || h.Config["suite"] != "s1" || h.Config["adapter"] != nil {
		t.Fatalf("harbor = %+v", h)
	}
	if b := got["bare"]; b.Adapter != "x" || b.Enabled || b.Config != nil {
		t.Fatalf("bare = %+v", b)
	}
	if none, err := Evaluators(core.Definition{}); none != nil || err != nil {
		t.Fatalf("absent section = %v %v", none, err)
	}
}
