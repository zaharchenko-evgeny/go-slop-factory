package cli

import (
	"bytes"
	"context"
	"strings"
	"testing"
)

func TestTUICommandMissingDefinition(t *testing.T) {
	var out, errBuf bytes.Buffer
	app, err := NewApp(strings.NewReader(""), &out, &errBuf)
	if err != nil {
		t.Fatal(err)
	}
	err = app.Run(context.Background(), []string{"-C", t.TempDir(), "tui"})
	if err == nil {
		t.Fatal("expected error for missing factory.yaml")
	}
	if strings.Contains(err.Error(), "unknown command") {
		t.Fatalf("tui command not registered: %v", err)
	}
}
