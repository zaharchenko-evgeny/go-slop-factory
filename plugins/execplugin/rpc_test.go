package execplugin_test

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/execplugin"
)

// TestClientCallTimeoutRestartsHungPlugin runs under -race: a timed-out or cancelled call must not
// race its I/O goroutine against the reset, and the next call must start a fresh process.
func TestClientCallTimeoutRestartsHungPlugin(t *testing.T) {
	record := filepath.Join(t.TempDir(), "eff.txt")
	cfg := helperConfig(t, record)
	cfg["timeout"] = "500ms"
	cfg["kinds"] = []string{"custom.hang", "custom.ping"}
	h, err := execplugin.NewEffectHandler("hang", cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer h.Close()

	for i := range 3 {
		err := h.Apply(context.Background(), core.Effect{Kind: "custom.hang", Key: "h"})
		if !errors.Is(err, context.DeadlineExceeded) {
			t.Fatalf("timeout call %d: err = %v, want deadline exceeded", i, err)
		}
		ctx, cancel := context.WithCancel(context.Background())
		time.AfterFunc(20*time.Millisecond, cancel)
		if err := h.Apply(ctx, core.Effect{Kind: "custom.hang", Key: "h"}); !errors.Is(err, context.Canceled) {
			t.Fatalf("cancelled call %d: err = %v, want canceled", i, err)
		}
		// A context that is already done resets while the I/O goroutine may not have started yet.
		if err := h.Apply(ctx, core.Effect{Kind: "custom.ping", Key: "p"}); !errors.Is(err, context.Canceled) {
			t.Fatalf("pre-cancelled call %d: err = %v, want canceled", i, err)
		}
		if err := h.Apply(context.Background(), core.Effect{Kind: "custom.ping", Key: "p"}); err != nil {
			t.Fatalf("call after timeout %d: %v", i, err)
		}
		if got, err := os.ReadFile(record); err != nil || string(got) != "effect:custom.ping:p" {
			t.Fatalf("record = %q, %v", got, err)
		}
		_ = os.Remove(record)
	}
}

// TestClientCallTimeoutWithChildHoldingStdout covers a script whose own child keeps stdout open
// after the script is killed; the timeout must still return promptly.
func TestClientCallTimeoutWithChildHoldingStdout(t *testing.T) {
	script := filepath.Join(t.TempDir(), "hang.sh")
	if err := os.WriteFile(script, []byte("#!/bin/sh\nread -r line\nsleep 5 &\nwait\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	c, err := execplugin.NewClient(execplugin.Config{Command: script, Timeout: 200 * time.Millisecond})
	if err != nil {
		t.Fatal(err)
	}
	defer c.Close()
	start := time.Now()
	if err := c.Call(context.Background(), "x", nil, nil); !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("err = %v, want deadline exceeded", err)
	}
	if d := time.Since(start); d > 3*time.Second {
		t.Fatalf("timed-out call took %s, want it to return without waiting for the child", d)
	}
}
