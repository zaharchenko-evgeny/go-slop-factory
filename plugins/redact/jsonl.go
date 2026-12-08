package redact

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"path/filepath"
)

// EncodeJSONLine marshals v, redacts every string value (leaving JSON escapes intact),
// and returns a single newline-terminated JSON line.
func EncodeJSONLine(v any) ([]byte, error) {
	raw, err := json.Marshal(v)
	if err != nil {
		return nil, fmt.Errorf("encode json line: %w", err)
	}
	dec := json.NewDecoder(bytes.NewReader(raw))
	dec.UseNumber() // preserve exact integer precision (e.g. nanosecond durations)
	var tree any
	if err := dec.Decode(&tree); err != nil {
		return nil, fmt.Errorf("decode json line: %w", err)
	}
	var buf bytes.Buffer
	enc := json.NewEncoder(&buf)
	enc.SetEscapeHTML(false)
	if err := enc.Encode(redactTree(tree)); err != nil {
		return nil, fmt.Errorf("encode redacted json line: %w", err)
	}
	return buf.Bytes(), nil
}

// AppendJSONLine encodes v with value-level redaction and writes it to w when non-nil,
// otherwise creating parent directories and appending to path.
func AppendJSONLine(w io.Writer, path string, v any) error {
	line, err := EncodeJSONLine(v)
	if err != nil {
		return err
	}
	if w != nil {
		if _, err := w.Write(line); err != nil {
			return fmt.Errorf("write json line: %w", err)
		}
		return nil
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		return fmt.Errorf("create jsonl dir: %w", err)
	}
	f, err := os.OpenFile(path, os.O_APPEND|os.O_CREATE|os.O_WRONLY, 0o644)
	if err != nil {
		return fmt.Errorf("open jsonl file: %w", err)
	}
	_, err = f.Write(line)
	return errors.Join(err, f.Close())
}

func redactTree(v any) any {
	switch t := v.(type) {
	case string:
		return String(t)
	case map[string]any:
		for k, x := range t {
			t[k] = redactTree(x)
		}
	case []any:
		for i, x := range t {
			t[i] = redactTree(x)
		}
	}
	return v
}
