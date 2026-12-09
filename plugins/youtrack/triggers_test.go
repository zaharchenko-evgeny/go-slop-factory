package youtrack

import (
	"reflect"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/triggerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

func triggerMapper(t *testing.T, adapter string) triggerkit.Mapper {
	t.Helper()
	reg := core.NewRegistry()
	if err := reg.Register(Plugin()); err != nil {
		t.Fatal(err)
	}
	fn, ok := triggerkit.Lookup(reg, core.DomainCore, adapter)
	if !ok {
		t.Fatalf("no %s trigger mapper", adapter)
	}
	return fn
}

func native(source, eventType string, filters map[string]string) []triggerkit.Native {
	return []triggerkit.Native{{Source: source, Type: eventType, Filters: filters}}
}

type triggerCase struct {
	name string
	req  triggerkit.Request
	want []triggerkit.Native // nil: not handled
}

func runTriggerCases(t *testing.T, fn triggerkit.Mapper, cases []triggerCase) {
	t.Helper()
	for _, c := range cases {
		got, ok := fn(c.req)
		if ok != (c.want != nil) || !reflect.DeepEqual(got, c.want) {
			t.Errorf("%s: got %+v ok=%v, want %+v", c.name, got, ok, c.want)
		}
	}
}

func TestYouTrackMapper(t *testing.T) {
	tracker := trackerkit.Config{Project: "FX"}
	runTriggerCases(t, triggerMapper(t, "youtrack"), []triggerCase{
		{"stage", triggerkit.Request{Event: core.EventStageChanged, Tracker: tracker, Filters: map[string]string{"state": "Open", "assignee": "bot"}},
			native("youtrack", "issueUpdated", map[string]string{"state": "Open", "assignee": "bot", "projectShortName": "FX"})},
		{"label as tag", triggerkit.Request{Event: trackerkit.EventLabelAdded, Filters: map[string]string{"label": "ai"}},
			native("youtrack", "issueUpdated", map[string]string{"tag": "ai"})},
		{"manual", triggerkit.Request{Event: core.EventManual}, native("youtrack", "issueUpdated", nil)},
		{"native created", triggerkit.Request{Event: "issueCreated", Tracker: tracker, Filters: map[string]string{
			"summaryMatch": "bug", "tagsAll": "a,b", "tagsAny": "c", "tagsNone": "d", "summary": "x", "projectShortName": "OTHER"}},
			native("youtrack", "issueCreated", map[string]string{"summaryMatch": "bug", "tagsAll": "a,b", "tagsAny": "c", "tagsNone": "d", "summary": "x", "projectShortName": "OTHER"})},
		{"native updated", triggerkit.Request{Event: "issueUpdated"}, native("youtrack", "issueUpdated", nil)},
		{"pr event", triggerkit.Request{Event: vcs.EventPROpened}, nil},
	})
}
