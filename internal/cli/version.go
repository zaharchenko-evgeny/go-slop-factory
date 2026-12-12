package cli

import (
	"flag"
	"fmt"
	"os"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// Version is the engine build of this binary. The release build sets it with
// -ldflags "-X .../internal/cli.Version=<v>"; a source build reports "dev".
var Version = "dev"

// versionInfo is the JSON shape of `factory version --json`.
type versionInfo struct {
	Version string `json:"version"`
}

func (a *App) cmdVersion(args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("version", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	fs.BoolVar(&jsonOut, "json", jsonOut, "output JSON")
	if err := fs.Parse(args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	if jsonOut {
		return writeJSON(a.Stdout, versionInfo{Version: Version})
	}
	fmt.Fprintln(a.Stdout, Version)
	return nil
}

// versionVerdict compares a binary version with the engine a definition pins. A warning goes to the
// caller; an error stops the command. A dev build only warns, and so does a mismatch the operator
// allowed, because a release build that differs from the pin is not the build the definition wants.
func versionVerdict(binary string, spec runtimekit.EngineSpec, allowMismatch bool) (warning string, err error) {
	if spec.Version == "" || binary == spec.Version {
		return "", nil
	}
	if binary == "dev" {
		return fmt.Sprintf("this is a dev build; the definition pins engine %s", spec.Version), nil
	}
	if allowMismatch {
		return fmt.Sprintf("factory version %s differs from the pinned engine %s; FACTORY_ALLOW_VERSION_MISMATCH=1 is set", binary, spec.Version), nil
	}
	return "", fmt.Errorf("factory version %s differs from the pinned engine %s: install %s, change engine.version, or set FACTORY_ALLOW_VERSION_MISMATCH=1", binary, spec.Version, spec.Version)
}

// checkEngineVersion enforces the engine pin of def, printing any warning to stderr.
func (a *App) checkEngineVersion(def core.Definition) error {
	spec, err := runtimekit.EngineOf(def.Factory)
	if err != nil {
		return err
	}
	warning, err := versionVerdict(Version, spec, os.Getenv("FACTORY_ALLOW_VERSION_MISMATCH") == "1")
	if warning != "" {
		fmt.Fprintf(a.Stderr, "warning: %s\n", warning)
	}
	return err
}
