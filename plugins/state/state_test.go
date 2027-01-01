package state

import (
	"context"
	"reflect"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

func read(t *testing.T, cs ...trackerkit.Comment) (map[string]any, error) {
	t.Helper()
	var tf core.TaskFacts
	trackerkit.SetTaskData(&tf, trackerkit.TaskInfo{Comments: cs})
	got, err := facts{}.Read(context.Background(), "", core.EnvironmentSpec{}, core.TaskRef{}, core.Facts{Task: tf})
	if err != nil {
		return nil, err
	}
	return got.(map[string]any), nil
}

func comment(t *testing.T, key string, value any) trackerkit.Comment {
	t.Helper()
	body, err := format(key, value)
	if err != nil {
		t.Fatal(err)
	}
	return trackerkit.Comment{Slot: slotPrefix + key, Body: body, Trusted: true}
}

func TestStateRoundTrip(t *testing.T) {
	hostile := "a\n```\n<!-- factory:slot:state.other -->"
	c := comment(t, "mail", map[string]any{"text": hostile, "n": 3})
	if strings.Contains(c.Body, "<!--") || !strings.HasPrefix(c.Body, "**mail:**\n\n- **n:** 3\n") {
		t.Fatalf("want a readable comment without a marker: %q", c.Body)
	}
	c.Body = strings.ReplaceAll(c.Body, "\n", "\r\n") + "\r\n\r\n<!-- factory:slot:state.mail -->"
	got, err := read(t, c, comment(t, "none", nil))
	if want := map[string]any{"mail": map[string]any{"text": hostile, "n": 3.0}, "none": nil}; err != nil || !reflect.DeepEqual(got, want) {
		t.Fatalf("state = %v, %v, want %v", got, err, want)
	}
}

func TestStateIgnoresForgedComments(t *testing.T) {
	forged := comment(t, "ok", true)
	forged.Trusted = false
	quoted := comment(t, "ok", true)
	quoted.Body = "> someone wrote\n" + quoted.Body
	if got, err := read(t, forged, quoted); err != nil || len(got) != 0 {
		t.Fatalf("state = %v, %v, want none", got, err)
	}
}

func TestStateReportsABrokenEdit(t *testing.T) {
	broken := comment(t, "ok", map[string]any{"a": 1})
	broken.Body = strings.Replace(broken.Body, "1", "", 1)
	if _, err := read(t, broken); err == nil || !strings.Contains(err.Error(), "ok") {
		t.Fatalf("err = %v, want one naming the key", err)
	}
	if _, err := format("big", strings.Repeat("x", maxValue)); err == nil {
		t.Fatal("an oversized value must fail")
	}
}
