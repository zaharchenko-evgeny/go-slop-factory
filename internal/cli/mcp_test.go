package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

func TestServeStdioMCP(t *testing.T) {
	out := t.TempDir()
	in := strings.Join([]string{
		`{"jsonrpc":"2.0","id":1,"method":"initialize","params":{}}`,
		`{"jsonrpc":"2.0","method":"notifications/initialized"}`,
		`{"jsonrpc":"2.0","id":2,"method":"tools/list"}`,
		`{"jsonrpc":"2.0","id":3,"method":"tools/call","params":{"name":"factory_outcome","arguments":{"node":"n","outcome":"done","summary":"s"}}}`,
		`{"jsonrpc":"2.0","id":4,"method":"tools/call","params":{"name":"factory_status","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":5,"method":"tools/call","params":{"name":"factory_outcome","arguments":{}}}`,
		`{"jsonrpc":"2.0","id":6,"method":"bogus"}`,
	}, "\n") + "\n"
	var w bytes.Buffer
	status := func() (any, error) { return map[string]any{"stage": "dev"}, nil }
	if err := serveStdioMCP(context.Background(), strings.NewReader(in), &w, out, status); err != nil {
		t.Fatal(err)
	}
	var resps []map[string]any
	for _, l := range strings.Split(strings.TrimSpace(w.String()), "\n") {
		var m map[string]any
		if err := json.Unmarshal([]byte(l), &m); err != nil {
			t.Fatal(err)
		}
		resps = append(resps, m)
	}
	if len(resps) != 6 { // notification gets no reply
		t.Fatalf("want 6 responses, got %d: %s", len(resps), w.String())
	}
	if !strings.Contains(w.String(), "factory_outcome") || !strings.Contains(w.String(), "factory_status") {
		t.Fatal("tools/list missing tools")
	}
	if !strings.Contains(w.String(), `stage\":\"dev`) {
		t.Fatalf("status missing: %s", w.String())
	}
	if resps[4]["result"].(map[string]any)["isError"] != true {
		t.Fatal("empty outcome should be a tool error")
	}
	if resps[5]["error"] == nil {
		t.Fatal("unknown method should error")
	}
	rep, err := runtimekit.ReadOutcome(out)
	if err != nil || rep.Outcome != "done" || rep.Node != "n" || rep.DataString("summary") != "s" {
		t.Fatalf("outcome %+v %v", rep, err)
	}
}

func TestServeStdioMCPContextCancel(t *testing.T) {
	pr, pw, err := os.Pipe()
	if err != nil {
		t.Fatal(err)
	}
	defer pw.Close()
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	err = serveStdioMCP(ctx, pr, &bytes.Buffer{}, t.TempDir(), nil)
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("got %v", err)
	}
}
