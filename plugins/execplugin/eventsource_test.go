package execplugin_test

import (
	"bufio"
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/execplugin"
)

func TestEventSourcePollsProgramAndAdvancesSince(t *testing.T) {
	r := core.NewRegistry()
	if err := r.Register(execplugin.Plugin()); err != nil {
		t.Fatal(err)
	}
	factory, ok := core.LookupEventSource(r, "exec")
	if !ok {
		t.Fatal("exec event source not registered")
	}
	if src, err := factory(core.Definition{}, map[string]any{"poll_interval": "1s"}); src != nil || err != nil {
		t.Fatalf("without exec_event_source: %v, %v; want nil, nil", src, err)
	}

	dir := t.TempDir()
	record := filepath.Join(dir, "requests.jsonl")
	script := filepath.Join(dir, "events.sh")
	body := `#!/bin/sh
while IFS= read -r line; do
  printf '%s\n' "$line" >> "` + record + `"
  id=$(printf '%s' "$line" | sed -n 's/.*"id":\([0-9]*\).*/\1/p')
  printf '{"jsonrpc":"2.0","id":%s,"result":[{"key":"ev-%s","kind":"custom.wake"}]}\n' "$id" "$id"
done
`
	if err := os.WriteFile(script, []byte(body), 0o755); err != nil {
		t.Fatal(err)
	}
	src, err := factory(core.Definition{}, map[string]any{
		"exec_event_source": map[string]any{"command": script, "poll_interval": "20ms"},
	})
	if err != nil || src == nil {
		t.Fatalf("build: %v, %v", src, err)
	}

	ctx, cancel := context.WithCancel(context.Background())
	events := make(chan core.Event, 16)
	ran := make(chan error, 1)
	go func() { ran <- src.Run(ctx, func(ev core.Event) error { events <- ev; return nil }) }()
	for _, want := range []string{"ev-1", "ev-2", "ev-3"} {
		select {
		case ev := <-events:
			if ev.Key != want || ev.Kind != "custom.wake" {
				t.Fatalf("event = %+v, want key %s kind custom.wake", ev, want)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("no event %s", want)
		}
	}
	cancel()
	if err := <-ran; err != nil {
		t.Fatalf("Run: %v", err)
	}

	f, err := os.Open(record)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	var sinces []time.Time
	for sc := bufio.NewScanner(f); sc.Scan(); {
		var req struct {
			Method string `json:"method"`
			Params struct {
				Since time.Time `json:"since"`
			} `json:"params"`
		}
		if err := json.Unmarshal(sc.Bytes(), &req); err != nil || req.Method != "event_source.poll" {
			t.Fatalf("request %s: %v", sc.Bytes(), err)
		}
		sinces = append(sinces, req.Params.Since)
	}
	if len(sinces) < 3 || !sinces[1].After(sinces[0]) || !sinces[2].After(sinces[1]) {
		t.Fatalf("since values = %v, want each poll after a success to ask from a later time", sinces)
	}
}
