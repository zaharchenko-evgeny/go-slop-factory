package cli_test

import (
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/internal/embedded"
)

// doctorFactory writes a minimal factory definition whose defaults.env holds the credential specs
// under test, and returns its directory.
func doctorFactory(t *testing.T, envSpecs string) string {
	t.Helper()
	return doctorFactoryIn(t, t.TempDir(), envSpecs)
}

// doctorFactoryIn writes the same definition into dir, which may be a subdirectory of a repository.
func doctorFactoryIn(t *testing.T, dir, envSpecs string) string {
	t.Helper()
	tasks := filepath.Join(dir, "tasks")
	if err := os.MkdirAll(filepath.Join(dir, "roles", "dev"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(tasks, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "roles", "dev", "role.md"), []byte("# Dev role\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	factoryYAML := `
name: doctor-credentials
surface: local
trackers:
  md:
    adapter: markdown
    path: ` + tasks + `
    label_prefix: "factory:"
models:
  cheap: gpt-6-luna
roles:
  dev:
    prompt: roles/dev/role.md
agents:
  dev: { role: dev, model: cheap, harness: claude }
environments:
  main:
    tracker: md
surfaces:
  local:
    type: local
    executor: worktree
  air:
    type: air
executors:
  worktree: { type: worktree }
defaults:
  env:
` + envSpecs
	workflowYAML := `
stages:
  final: [done]
  working:
    in-dev: { node: implement, timeout: 30m }

nodes:
  implement:
    agent: dev
    on: [stage.changed]
    output: read-only
    outcomes:
      done:
        do:
          - stage.set: done
`
	if err := os.WriteFile(filepath.Join(dir, "factory.yaml"), []byte(factoryYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "workflow.yaml"), []byte(workflowYAML), 0o644); err != nil {
		t.Fatal(err)
	}
	return dir
}

// fakeGH puts a stub `gh auth token` on PATH so the credential probe is deterministic.
func fakeGH(t *testing.T, token string) {
	t.Helper()
	dir := t.TempDir()
	script := "#!/bin/sh\nprintf '%s\\n' '" + token + "'\n"
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
}

// doctorFindings runs doctor for the given surface and returns its output.
func doctorFindings(t *testing.T, dir, surface string) string {
	t.Helper()
	out, _, _ := runCLI(t, "-C", dir, "doctor", "--surface", surface)
	if !strings.Contains(out, "surface="+surface) {
		t.Fatalf("doctor did not take --surface %s:\n%s", surface, out)
	}
	return out
}

func TestDoctorCredentialsSkipSurfaceProvidedAndGHAuth(t *testing.T) {
	for _, k := range []string{"GH_TOKEN", "GITHUB_TOKEN", "AIR_TOKEN", "NEEDED_TOKEN"} {
		t.Setenv(k, "")
	}
	fakeGH(t, "tok-from-gh")
	dir := doctorFactory(t, `    GH_TOKEN: { required: true, secret: true, provided_by: surface }
    NEEDED_TOKEN: { required: true, secret: true }
`)

	// The local surface runs agents under a filtered env, so no gh login replaces the export.
	out := doctorFindings(t, dir, "local")
	if !strings.Contains(out, "required env var GH_TOKEN is not set") {
		t.Errorf("doctor hid a required export the local surface does not supply:\n%s", out)
	}
	if !strings.Contains(out, "required env var NEEDED_TOKEN is not set") {
		t.Errorf("doctor missed a truly missing credential:\n%s", out)
	}

	// Air injects a provided_by variable itself, so it needs no local export of it.
	out = doctorFindings(t, dir, "air")
	if strings.Contains(out, "required env var GH_TOKEN is not set") {
		t.Errorf("doctor warned about GH_TOKEN on the surface that supplies it:\n%s", out)
	}
	if !strings.Contains(out, "required env var NEEDED_TOKEN is not set") {
		t.Errorf("doctor missed a truly missing credential on air:\n%s", out)
	}
}

func TestDoctorCredentialsGitHubTokenFromGHLogin(t *testing.T) {
	for _, k := range []string{"GH_TOKEN", "GITHUB_TOKEN"} {
		t.Setenv(k, "")
	}
	dir := doctorFactory(t, `    GH_TOKEN: { required: true, secret: true }
`)

	fakeGH(t, "tok-from-gh")
	if out := doctorFindings(t, dir, "air"); strings.Contains(out, "required env var GH_TOKEN is not set") {
		t.Errorf("air deploys through the local gh login, so doctor must not demand an export:\n%s", out)
	}
	if out := doctorFindings(t, dir, "local"); !strings.Contains(out, "required env var GH_TOKEN is not set") {
		t.Errorf("local agents need the export even when gh is logged in:\n%s", out)
	}

	t.Setenv("PATH", t.TempDir())
	for _, surface := range []string{"air", "local"} {
		if out := doctorFindings(t, dir, surface); !strings.Contains(out, "required env var GH_TOKEN is not set") {
			t.Errorf("doctor missed GH_TOKEN on %s with no env var and no gh login:\n%s", surface, out)
		}
	}
}

func TestDoctorChecksAirStartupScript(t *testing.T) {
	dir := doctorFactory(t, `    GH_TOKEN: { required: true, secret: true, provided_by: surface }
`)
	if out := doctorFindings(t, dir, "air"); !strings.Contains(out, "air-startup") || !strings.Contains(out, "is missing") {
		t.Fatalf("doctor missed the missing Air startup script:\n%s", out)
	}
	// Air runs the script only for the surface being deployed, so an unselected Air surface is not
	// an error: this repository keeps its definition in factory/ and defaults to the local surface.
	if out := doctorFindings(t, dir, "local"); strings.Contains(out, "air-startup") {
		t.Fatalf("doctor flagged the startup script of an unselected Air surface:\n%s", out)
	}

	p := filepath.Join(dir, ".air", "cloud", "startup.sh")
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out := doctorFindings(t, dir, "air"); !strings.Contains(out, "not executable") {
		t.Fatalf("doctor missed a non-executable Air startup script:\n%s", out)
	}

	if err := os.Chmod(p, 0o755); err != nil {
		t.Fatal(err)
	}
	if out := doctorFindings(t, dir, "air"); strings.Contains(out, "air-startup") {
		t.Fatalf("doctor flagged an executable Air startup script:\n%s", out)
	}
}

// TestDoctorChecksAirStartupScriptAtRepositoryRoot pins where Air looks for the script: the root of
// the checkout, which is above a definition kept in a subdirectory.
func TestDoctorChecksAirStartupScriptAtRepositoryRoot(t *testing.T) {
	root := t.TempDir()
	if err := os.MkdirAll(filepath.Join(root, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	dir := doctorFactoryIn(t, filepath.Join(root, "factory"), "")
	if out := doctorFindings(t, dir, "air"); !strings.Contains(out, "air-startup") {
		t.Fatalf("doctor missed the missing Air startup script in the repository root:\n%s", out)
	}

	p := filepath.Join(root, embedded.AirStartupScript)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o755); err != nil {
		t.Fatal(err)
	}
	if out := doctorFindings(t, dir, "air"); strings.Contains(out, "air-startup") {
		t.Fatalf("doctor did not look for the script in the repository root:\n%s", out)
	}
}

func TestDoctorRejectsUnknownProvidedBy(t *testing.T) {
	dir := doctorFactory(t, `    GH_TOKEN: { required: true, secret: true, provided_by: cloud }
`)
	out, _, err := runCLI(t, "-C", dir, "doctor")
	if err == nil {
		t.Fatalf("doctor accepted an unknown provided_by:\n%s", out)
	}
	if !strings.Contains(out, `unknown provided_by "cloud"`) {
		t.Errorf("doctor did not name the bad provided_by value:\n%s", out)
	}
}

func TestDoctorWarnsAboutADirtyDefinitionCheckout(t *testing.T) {
	dir := doctorFactory(t, `    GH_TOKEN: { required: true, secret: true }
`)
	runGit(t, dir, "init", "-b", "main")
	runGit(t, dir, "add", ".")
	runGit(t, dir, "commit", "-m", "init")
	if out := doctorFindings(t, dir, "local"); strings.Contains(out, "uncommitted changes") {
		t.Fatalf("doctor warned on a committed definition checkout:\n%s", out)
	}

	// An uncommitted edit is what a `script` tool used to measure on every run.
	role := filepath.Join(dir, "roles", "dev", "role.md")
	if err := os.WriteFile(role, []byte("# Dev role, edited\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out := doctorFindings(t, dir, "local"); !strings.Contains(out, "uncommitted changes") {
		t.Errorf("doctor missed a dirty definition checkout:\n%s", out)
	}
}

// The team setup script is the one setup entry point, so doctor reports it for every surface, not
// only for Air.
func TestDoctorChecksTeamSetupScript(t *testing.T) {
	dir := doctorFactory(t, `    GH_TOKEN: { required: true, secret: true, provided_by: surface }
`)
	for _, surface := range []string{"local", "air"} {
		if out := doctorFindings(t, dir, surface); !strings.Contains(out, "setup-script") || !strings.Contains(out, "is missing") {
			t.Fatalf("doctor missed the missing team setup script on %s:\n%s", surface, out)
		}
	}
	p := embedded.TeamSetupPath(dir)
	if err := os.WriteFile(p, []byte("#!/bin/sh\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if out := doctorFindings(t, dir, "local"); !strings.Contains(out, "not executable") {
		t.Fatalf("doctor missed a non-executable team setup script:\n%s", out)
	}
	if err := os.Chmod(p, 0o755); err != nil {
		t.Fatal(err)
	}
	if out := doctorFindings(t, dir, "local"); strings.Contains(out, "setup-script") {
		t.Fatalf("doctor flagged an executable team setup script:\n%s", out)
	}
}
