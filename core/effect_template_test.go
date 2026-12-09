package core

import "testing"

func TestCompileEffectsRejectsOnAndTarget(t *testing.T) {
	_, err := compileEffects([]map[string]any{{"review.put": nil, "on": "pr", "target": "env"}})
	want := `effect entry sets both "on" and "target"; use one`
	if err == nil || err.Error() != want {
		t.Fatalf("err = %v, want %q", err, want)
	}
	got, err := compileEffects([]map[string]any{{"review.put": map[string]any{"v": 1}, "on": "pr"}})
	if err != nil || got[0].Target != "pr" || got[0].Args["v"] != 1 {
		t.Fatalf("got %+v, %v", got, err)
	}
}
