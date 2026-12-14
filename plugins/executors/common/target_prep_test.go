package common

import (
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// ApplyBinDirs and ParseBinDirs read setup.sh's output the same way, in the target's shell and in Go.
func TestApplyBinDirsMatchesParseBinDirs(t *testing.T) {
	out := "/a/bin\n\n  /b's dir/bin  \n/c/bin\n"
	script := "_setup_dirs=" + ShQuote(out) + "; PATH=/base; " + ApplyBinDirs + `printf '%s' "$PATH"`
	got, err := exec.Command("sh", "-c", script).Output()
	if err != nil {
		t.Fatal(err)
	}
	want := strings.Join(append(ParseBinDirs(out), "/base"), ":")
	if string(got) != want {
		t.Fatalf("shell PATH = %q, want %q", got, want)
	}
}

func TestTeamEnvSetupPathSkipsTheTeamSetupScript(t *testing.T) {
	def := t.TempDir()
	spec := func(setup string) runtimekit.WorkspaceSpec {
		return runtimekit.WorkspaceSpec{Environment: core.EnvironmentSpec{Setup: setup}}
	}
	for setup, want := range map[string]string{
		"":                 "",
		"setup.sh":         "",
		"./setup.sh":       "",
		"scripts/setup.sh": filepath.Join(def, "scripts", "setup.sh"),
	} {
		if got := TeamEnvSetupPath(def, spec(setup)); got != want {
			t.Errorf("TeamEnvSetupPath(%q) = %q, want %q", setup, got, want)
		}
	}
}
