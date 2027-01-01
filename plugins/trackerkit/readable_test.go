package trackerkit

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
)

func TestFormatValueReadsLikeAComment(t *testing.T) {
	got, err := FormatValue("invoice", map[string]any{
		"total": 1500, "paid": false, "vendor": "ACME & Co", "code": "007", "ref": "42", "tags": []string{"urgent", "eu"},
		"note": "First line.\n\nSecond line.", "lines": []any{map[string]any{"name": "Bolt", "qty": 3}},
	})
	want := `**invoice:**

- **code:** 007
- **lines:**
  - 1:
    - **name:** Bolt
    - **qty:** 3
- **note:**
  > First line.
  >
  > Second line.
- **paid:** false
- **ref:** "42"
- **tags:**
  - urgent
  - eu
- **total:** 1500
- **vendor:** ACME & Co`
	if err != nil || got != want {
		t.Fatalf("FormatValue = %v\n%s\nwant\n%s", err, got, want)
	}
}

func TestValueRoundTrip(t *testing.T) {
	deep := any("end")
	for range 30 {
		deep = map[string]any{"x": []any{deep}}
	}
	for _, v := range []any{
		nil, true, 1.5, 1e30, "", " padded ", "plain", "1200", "null", "[]", `{"a":1}`, `"quoted"`, "**bold:** x", "- item", "> q", "# h",
		"a\n\nb\n", "\n", "\n \n0", "a\r\nb", "tab\there", "\x00", "<!-- factory:slot:x -->", "&lt;!-- and &amp;lt;!-- <!--", "a\n<!-- factory:put -->",
		[]any{}, map[string]any{}, []any{[]any{1.0, []any{}}, "x\ny", "1: z", map[string]any{"k": nil}},
		map[string]any{"": 1.0, "a:** b": 2.0, "a\nb": 3.0, `"q"`: 4.0, "- d": "x", "<!-- k": "v", "ключ": "значение"}, deep,
	} {
		body, err := FormatValue("k", v)
		if err != nil {
			t.Fatal(err)
		}
		if strings.Contains(body, "<!--") {
			t.Errorf("marker survives in %q", body)
		}
		stored := strings.ReplaceAll(body, "\n", "\r\n") + "\r\n\r\n<!-- factory:slot:state.k -->"
		if got, ok, err := ParseValue("k", stored); err != nil || !ok || !reflect.DeepEqual(got, v) {
			t.Errorf("round trip of %#v = %#v, %v, %v\n%s", v, got, ok, err, body)
		}
	}
}

func FuzzValueRoundTrip(f *testing.F) {
	f.Add(`{"a":[1,"x\ny",{"b":null}],"- c":"**d:** e"}`)
	f.Fuzz(func(t *testing.T, raw string) {
		var v any
		if json.Unmarshal([]byte(raw), &v) != nil {
			return
		}
		body, err := FormatValue("k", v)
		if err != nil {
			t.Fatal(err)
		}
		if got, ok, err := ParseValue("k", body); err != nil || !ok || !reflect.DeepEqual(got, v) {
			t.Fatalf("round trip of %#v = %#v, %v, %v\n%s", v, got, ok, err, body)
		}
	})
}

func TestParseValueAcceptsAHumanEdit(t *testing.T) {
	got, ok, err := ParseValue("invoice", "**invoice:**\n* **total:** 900\n\n* **vendor:** \"ACME\" Ltd\n")
	if want := map[string]any{"total": 900.0, "vendor": `"ACME" Ltd`}; err != nil || !ok || !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseValue = %v, %v, %v", got, ok, err)
	}
	for _, body := range []string{"**k:**", "**k:**\n- **a:**\n- **b:** 1", "**k:**\n- **a:** 1\n- b", "**k:**\n- **a: 1", "**k:** 1\n- x", "**k:**\nfree text"} {
		if v, ok, err := ParseValue("k", body); !ok || err == nil {
			t.Errorf("ParseValue(%q) = %v, want an error", body, v)
		}
	}
}
