package cli

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
)

func TestJSONFieldTakesJSONFilesAndPlainText(t *testing.T) {
	file := filepath.Join(t.TempDir(), "list.json")
	if err := os.WriteFile(file, []byte(`["a"]`), 0o644); err != nil {
		t.Fatal(err)
	}
	for raw, want := range map[string]any{
		`{"k":1}`: map[string]any{"k": 1.0}, `"quoted"`: "quoted", "12": 12.0, "true": true,
		file: []any{"a"}, "@" + file: []any{"a"},
		"CI red: flaky test": "CI red: flaky test", "12 tests fail": "12 tests fail", "to do": "to do",
	} {
		if got, err := parseJSONValue(raw, false); err != nil || !reflect.DeepEqual(got, want) {
			t.Errorf("%q = %#v, %v, want %#v", raw, got, err, want)
		}
	}
	for _, raw := range []string{`{"k":`, `[a]`, "", "missing.json", "@missing"} {
		if got, err := parseJSONValue(raw, false); err == nil {
			t.Errorf("%q = %#v, want an error", raw, got)
		}
	}
}
