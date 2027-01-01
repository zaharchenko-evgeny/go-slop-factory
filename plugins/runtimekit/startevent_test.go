package runtimekit

import (
	"encoding/json"
	"reflect"
	"strings"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func TestStartedBySurvivesTheChainAndTheJournal(t *testing.T) {
	root := core.Event{Kind: "webhook", At: time.Unix(0, 0), Data: map[string]any{"payload": map[string]any{"subject": "hi"}}}
	by := StartedBy(root)
	fin := core.Event{Kind: core.EventRunFinished, Data: FinishedData(RunMeta{StartedBy: by}, map[string]any{"node": "a"})}
	raw, err := json.Marshal(fin)
	if err != nil {
		t.Fatal(err)
	}
	var stored core.Event
	if err := json.Unmarshal(raw, &stored); err != nil {
		t.Fatal(err)
	}
	if got := StartedBy(stored); !reflect.DeepEqual(got, by) {
		t.Fatalf("after a restart the chain sees %v, want %v", got, by)
	}
	if data := FinishedData(RunMeta{}, map[string]any{"node": "a"}); len(data) != 1 {
		t.Fatalf("a run of a task carries no event: %v", data)
	}
}

func TestRenderStartEventDropsOversizedData(t *testing.T) {
	if s, err := RenderStartEvent(nil); s != "" || err != nil {
		t.Fatalf("nil = %q, %v", s, err)
	}
	s, err := RenderStartEvent(StartedBy(core.Event{Kind: "webhook", Data: map[string]any{"payload": strings.Repeat("x", maxStartEvent)}}))
	if err != nil {
		t.Fatal(err)
	}
	var got map[string]any
	if err := json.Unmarshal([]byte(s), &got); err != nil {
		t.Fatal(err)
	}
	if _, has := got["data"]; has || got["truncated"] != true || got["kind"] != "webhook" {
		t.Fatalf("oversized event = %v", got)
	}
}
