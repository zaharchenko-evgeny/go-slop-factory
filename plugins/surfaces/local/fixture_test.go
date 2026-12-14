package local_test

import (
	"os"
	"path/filepath"
	"testing"

	agentkittest "github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit/kittest"
)

// TestFixtureBuildsFromAnotherPackage guards the sample definition's path: go test runs every
// package in its own directory, so the fixture must not read testdata relative to the caller's cwd.
func TestFixtureBuildsFromAnotherPackage(t *testing.T) {
	f := agentkittest.New(t)
	for _, name := range []string{"factory.yaml", "workflow.yaml"} {
		if _, err := os.Stat(filepath.Join(f.TeamDir, name)); err != nil {
			t.Fatalf("team definition: %v", err)
		}
	}
	if _, err := f.Validate(); err != nil {
		t.Fatalf("validate the fixture definition: %v", err)
	}
}
