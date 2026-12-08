package redact

import (
	"bytes"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestEncodeJSONLineRedactsValuesWithoutBreakingEscapes(t *testing.T) {
	in := map[string]any{
		"msg":    `Authorization: Bearer secret123\n"quoted" perm:abc-123`,
		"nested": []any{map[string]any{"tok": "ghp_1234567890abcdef"}},
		"nanos":  int64(9007199254740993),
	}
	line, err := EncodeJSONLine(in)
	if err != nil {
		t.Fatalf("EncodeJSONLine: %v", err)
	}
	if strings.Contains(string(line), "secret123") || strings.Contains(string(line), "abc-123") || strings.Contains(string(line), "1234567890") {
		t.Fatalf("secrets leaked: %s", line)
	}
	var parsed map[string]any
	dec := json.NewDecoder(bytes.NewReader(line))
	dec.UseNumber()
	if err := dec.Decode(&parsed); err != nil {
		t.Fatalf("redacted output is invalid JSON (%v): %s", err, line)
	}
	if got := parsed["nanos"].(json.Number).String(); got != "9007199254740993" {
		t.Fatalf("int64 precision lost: got %s", got)
	}
}

func TestAppendJSONLineWritesWriterAndFile(t *testing.T) {
	var buf bytes.Buffer
	if err := AppendJSONLine(&buf, "", map[string]any{"k": "ghp_secret"}); err != nil {
		t.Fatalf("AppendJSONLine writer: %v", err)
	}
	if !strings.Contains(buf.String(), "ghp_[REDACTED]") {
		t.Fatalf("unexpected writer output: %s", buf.String())
	}

	p := filepath.Join(t.TempDir(), "sub", "out.jsonl")
	if err := AppendJSONLine(nil, p, map[string]any{"k": "Bearer mytok"}); err != nil {
		t.Fatalf("AppendJSONLine file: %v", err)
	}
	raw, err := os.ReadFile(p)
	if err != nil {
		t.Fatalf("read file: %v", err)
	}
	if !strings.Contains(string(raw), "Bearer [REDACTED]") {
		t.Fatalf("unexpected file output: %s", raw)
	}
}
