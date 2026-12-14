package runtimekit_test

import (
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit/kittest"
)

// The fixture exists so suites in other packages can drive a run. go test runs every test in its
// own package directory, so this lives outside plugins/runtimekit/kittest on purpose: it fails if
// the fixture reads its team definition through a working-directory-relative path.
func TestSharedFixtureIsUsableFromAnotherPackage(t *testing.T) {
	f := kittest.New(t)
	if _, err := f.Validate(); err != nil {
		t.Fatalf("fixture definition does not validate: %v", err)
	}
}
