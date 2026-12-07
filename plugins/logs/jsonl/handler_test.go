package logjsonl

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func TestJSONLAppendsRedactedLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "log.jsonl")
	h, err := New("jsonl", map[string]any{"path": path})
	if err != nil {
		t.Fatalf("New: %v", err)
	}
	eff := core.Effect{
		Key:  "run:1",
		Kind: core.EffectLogPut,
		Args: map[string]any{
			"header": "Authorization: Bearer secret-token",
			"url":    "https://files.example/x?X-Amz-Signature=abc123&n=1",
			"gh":     "ghp_AbC123",
		},
	}
	for range 2 {
		if err := h.Apply(context.Background(), eff); err != nil {
			t.Fatalf("Apply: %v", err)
		}
	}

	data, err := os.ReadFile(path)
	if err != nil {
		t.Fatalf("read log: %v", err)
	}
	lines := strings.Split(strings.TrimSpace(string(data)), "\n")
	if len(lines) != 2 {
		t.Fatalf("got %d lines, want 2:\n%s", len(lines), data)
	}
	for _, secret := range []string{"secret-token", "abc123", "AbC123"} {
		if strings.Contains(string(data), secret) {
			t.Errorf("log still contains %q:\n%s", secret, data)
		}
	}
	var rec map[string]any
	if err := json.Unmarshal([]byte(lines[0]), &rec); err != nil {
		t.Fatalf("line is not JSON: %v", err)
	}
	if rec["key"] != "run:1" || rec["kind"] != core.EffectLogPut {
		t.Fatalf("record = %v", rec)
	}
}

func TestJSONLRequiresPath(t *testing.T) {
	if _, err := New("jsonl", map[string]any{}); err == nil {
		t.Fatal("New without path succeeded, want error")
	}
}

func TestJSONLPluginRegistersHandler(t *testing.T) {
	r := core.NewRegistry()
	if err := r.Register(Plugin()); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if !r.HasEffectHandler("jsonl") {
		t.Fatal("jsonl handler not registered")
	}
}
