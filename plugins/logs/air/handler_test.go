package logair

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func TestAirFormatsRedactedRecord(t *testing.T) {
	path := filepath.Join(t.TempDir(), "air.log")
	h, err := New("air", map[string]any{"path": path})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	eff := core.Effect{
		Key:  "run:r1:air",
		Kind: core.EffectLogPut,
		Args: map[string]any{
			"run_id":    "r1",
			"node":      "implement",
			"air_url":   "https://air.example/runs/r1?X-Amz-Signature=abc123",
			"auth_note": "Bearer tok-999",
		},
	}
	if err := h.Apply(context.Background(), eff); err != nil {
		t.Fatalf("Apply: %v", err)
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	line := strings.TrimSpace(string(data))
	for _, secret := range []string{"abc123", "tok-999", "X-Amz"} {
		if strings.Contains(line, secret) {
			t.Errorf("log still contains %q: %s", secret, line)
		}
	}
	for _, want := range []string{
		`key="run:r1:air"`,
		"kind=log.put",
		`run_id="r1"`,
		`node="implement"`,
		`air_url="https://air.example/runs/r1"`,
	} {
		if !strings.Contains(line, want) {
			t.Errorf("line missing %s: %s", want, line)
		}
	}
}

func TestAirWithoutPathDiscards(t *testing.T) {
	h, err := New("air", nil)
	if err != nil {
		t.Fatalf("New without path: %v", err)
	}
	if err := h.Apply(context.Background(), core.Effect{Key: "k", Kind: core.EffectLogPut}); err != nil {
		t.Fatalf("Apply: %v", err)
	}
}
