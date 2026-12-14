package cli_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	goruntime "runtime"
	"slices"
	"strings"
	"testing"
)

// setupFactory writes a definition whose one tool is a local binary, so setup installs it offline.
func setupFactory(t *testing.T) (dir string, payload []byte) {
	t.Helper()
	dir = t.TempDir()
	payload = []byte("#!/bin/sh\necho hello\n")
	if err := os.MkdirAll(filepath.Join(dir, "dl"), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "dl", "hello"), payload, 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(dir, "tasks"), 0o755); err != nil {
		t.Fatal(err)
	}
	sum := sha256.Sum256(payload)
	platform := goruntime.GOOS + "/" + goruntime.GOARCH
	factoryYAML := fmt.Sprintf(`
name: setup-test
surface: local
trackers:
  md: { adapter: markdown, path: %s }
roles:
  dev: {}
agents:
  dev: { role: dev, harness: command }
tools:
  bin:
    bin:
      - name: hello
        url: file://%s
        sha256: { %q: %q }
environments:
  main:
    tracker: md
    tools: [bin]
`, filepath.Join(dir, "tasks"), filepath.Join(dir, "dl", "hello"), platform, hex.EncodeToString(sum[:]))
	workflowYAML := `
stages:
  final: [done]
  working:
    in-dev: { node: implement, timeout: 30m }

nodes:
  implement:
    agent: dev
    on: [stage.changed]
    when: 'task.stage == "in-dev"'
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
	return dir, payload
}

func installedHello(t *testing.T, root string) []string {
	t.Helper()
	hits, err := filepath.Glob(filepath.Join(root, "bin", "*", "bin", "hello"))
	if err != nil {
		t.Fatal(err)
	}
	return hits
}

// factory setup installs the run's tools under --root and a repeat run is a no-op.
func TestSetupInstallsToolsIntoRootAndIsIdempotent(t *testing.T) {
	dir, payload := setupFactory(t)
	root := t.TempDir()
	if _, _, err := runCLI(t, "-C", dir, "setup", "--env", "main", "--agent", "dev", "--root", root); err != nil {
		t.Fatalf("setup: %v", err)
	}
	hits := installedHello(t, root)
	if len(hits) != 1 {
		t.Fatalf("installed = %v, want one tool", hits)
	}
	if got, err := os.ReadFile(hits[0]); err != nil || string(got) != string(payload) {
		t.Fatalf("installed binary = %q, %v", got, err)
	}

	// The marker makes the second run a no-op, even after the source disappears.
	if err := os.Remove(filepath.Join(dir, "dl", "hello")); err != nil {
		t.Fatal(err)
	}
	if _, _, err := runCLI(t, "-C", dir, "setup", "--env", "main", "--agent", "dev", "--root", root); err != nil {
		t.Fatalf("repeat setup: %v", err)
	}
	if hits := installedHello(t, root); len(hits) != 1 {
		t.Fatalf("repeat installed = %v", hits)
	}
}

// --skills-dir materializes the role's skills.
func TestSetupMaterializesSkillsOnRequest(t *testing.T) {
	dir, _ := setupFactory(t)
	skills := t.TempDir()
	if _, _, err := runCLI(t, "-C", dir, "setup", "--env", "main", "--role", "dev", "--root", t.TempDir(), "--skills-dir", skills); err != nil {
		t.Fatalf("setup: %v", err)
	}
	if entries, err := os.ReadDir(skills); err != nil || len(entries) == 0 {
		t.Fatalf("skills dir = %v, %v", entries, err)
	}
}

// Without --role, setup covers the whole environment: Air installs one tool root and skills dir per
// machine from its startup script.
func TestSetupWithoutRoleCoversTheEnvironment(t *testing.T) {
	dir, _ := setupFactory(t)
	root, skills := t.TempDir(), t.TempDir()
	if _, _, err := runCLI(t, "-C", dir, "setup", "--env", "main", "--root", root, "--skills-dir", skills); err != nil {
		t.Fatalf("setup: %v", err)
	}
	if hits := installedHello(t, root); len(hits) != 1 {
		t.Fatalf("installed = %v, want the environment's tool", hits)
	}
	if entries, err := os.ReadDir(skills); err != nil || len(entries) == 0 {
		t.Fatalf("skills dir = %v, %v", entries, err)
	}
}

func TestSetupRejectsUnknownNames(t *testing.T) {
	dir, _ := setupFactory(t)
	root := t.TempDir()
	for _, args := range [][]string{
		{"--env", "missing", "--root", root},
		{"--env", "main", "--role", "missing", "--root", root},
		{"--env", "main", "--agent", "missing", "--root", root},
		{"--env", "main"},
	} {
		_, _, err := runCLI(t, append([]string{"-C", dir, "setup"}, args...)...)
		if err == nil {
			t.Fatalf("setup %v: want an error", args)
		}
		if !strings.Contains(err.Error(), "missing") && !strings.Contains(err.Error(), "usage") {
			t.Fatalf("setup %v: error = %v", args, err)
		}
	}
}

// --offline names the tool a target without network lacks, and does nothing once the marker exists.
func TestSetupOfflineNamesAMissingToolAndSkipsAnInstalledOne(t *testing.T) {
	dir, _ := setupFactory(t)
	root := t.TempDir()
	_, _, err := runCLI(t, "-C", dir, "setup", "--env", "main", "--root", root, "--offline")
	if err == nil || !strings.Contains(err.Error(), "network mode none and tool bin is missing") {
		t.Fatalf("offline setup with no tool = %v, want the tool's name", err)
	}
	if hits := installedHello(t, root); len(hits) != 0 {
		t.Fatalf("offline setup installed %v", hits)
	}
	if _, _, err := runCLI(t, "-C", dir, "setup", "--env", "main", "--root", root); err != nil {
		t.Fatalf("setup: %v", err)
	}
	if _, _, err := runCLI(t, "-C", dir, "setup", "--env", "main", "--root", root, "--offline"); err != nil {
		t.Fatalf("offline setup with the tool installed: %v", err)
	}
}

// setupRoleFactory writes a definition with two roles, each owning one tool, so a caller can tell
// the environment's union of tools from one role's tools.
func setupRoleFactory(t *testing.T) string {
	t.Helper()
	dir := t.TempDir()
	payloads := map[string][]byte{"hello": []byte("#!/bin/sh\necho hello\n"), "bye": []byte("#!/bin/sh\necho bye\n")}
	sums := map[string]string{}
	if err := os.MkdirAll(filepath.Join(dir, "dl"), 0o755); err != nil {
		t.Fatal(err)
	}
	for name, payload := range payloads {
		if err := os.WriteFile(filepath.Join(dir, "dl", name), payload, 0o755); err != nil {
			t.Fatal(err)
		}
		sum := sha256.Sum256(payload)
		sums[name] = hex.EncodeToString(sum[:])
	}
	if err := os.MkdirAll(filepath.Join(dir, "tasks"), 0o755); err != nil {
		t.Fatal(err)
	}
	platform := goruntime.GOOS + "/" + goruntime.GOARCH
	factoryYAML := fmt.Sprintf(`
name: setup-roles
surface: local
trackers:
  md: { adapter: markdown, path: %s }
roles:
  dev: { tools: [hello] }
  qa: { tools: [bye] }
agents:
  dev: { role: dev, harness: command }
  qa: { role: qa, harness: command }
tools:
  hello:
    bin:
      - name: hello
        url: file://%s
        sha256: { %q: %q }
  bye:
    bin:
      - name: bye
        url: file://%s
        sha256: { %q: %q }
environments:
  main:
    tracker: md
`, filepath.Join(dir, "tasks"),
		filepath.Join(dir, "dl", "hello"), platform, sums["hello"],
		filepath.Join(dir, "dl", "bye"), platform, sums["bye"])
	workflowYAML := `
stages:
  final: [done]
  working:
    in-dev: { node: implement, timeout: 30m }
    in-qa: { node: check, timeout: 30m }
nodes:
  implement:
    agent: dev
    on: [stage.changed]
    when: 'task.stage == "in-dev"'
    outcomes:
      done:
        do:
          - stage.set: done
  check:
    agent: qa
    on: [stage.changed]
    when: 'task.stage == "in-qa"'
    outcomes:
      done:
        do:
          - stage.set: done
`
	for name, body := range map[string]string{"factory.yaml": factoryYAML, "workflow.yaml": workflowYAML} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// setupJSON is the report `factory setup --json` prints.
type setupJSON struct {
	Environment string   `json:"environment"`
	Role        string   `json:"role"`
	Root        string   `json:"root"`
	Bins        []string `json:"bins"`
}

// treeEntries lists every path under root, so a test can tell a repeat run that adds a tree entry.
func treeEntries(t *testing.T, root string) []string {
	t.Helper()
	var out []string
	err := filepath.WalkDir(root, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		out = append(out, p)
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	return out
}

// --json prints only the installed bin dirs, and a repeat run prints the same and adds no entry.
func TestSetupJSONPrintsExistingBinDirsAndRepeats(t *testing.T) {
	dir, _ := setupFactory(t)
	root := t.TempDir()
	out, _, err := runCLI(t, "-C", dir, "setup", "--env", "main", "--agent", "dev", "--root", root, "--json")
	if err != nil {
		t.Fatalf("setup --json: %v", err)
	}
	var rep setupJSON
	if err := json.Unmarshal([]byte(out), &rep); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, out)
	}
	if rep.Environment != "main" || rep.Root != root || len(rep.Bins) != 1 {
		t.Fatalf("report = %+v, want env main, root %s and one bin dir", rep, root)
	}
	if _, err := os.Stat(rep.Bins[0]); err != nil {
		t.Fatalf("reported bin dir %s is not installed: %v", rep.Bins[0], err)
	}
	before := treeEntries(t, root)
	again, _, err := runCLI(t, "-C", dir, "setup", "--env", "main", "--agent", "dev", "--root", root, "--json")
	if err != nil {
		t.Fatalf("repeat setup --json: %v", err)
	}
	if again != out {
		t.Fatalf("repeat output = %q, want %q", again, out)
	}
	if after := treeEntries(t, root); !slices.Equal(before, after) {
		t.Fatalf("repeat run added tree entries: %v -> %v", before, after)
	}
}

// The environment's tools cover every role that runs there, and --role narrows to one role's tools.
func TestSetupJSONCoversTheEnvironmentAndRoleNarrows(t *testing.T) {
	dir := setupRoleFactory(t)
	root := t.TempDir()
	envOut, _, err := runCLI(t, "-C", dir, "setup", "--env", "main", "--root", root, "--json")
	if err != nil {
		t.Fatalf("setup --json: %v", err)
	}
	var env setupJSON
	if err := json.Unmarshal([]byte(envOut), &env); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, envOut)
	}
	if len(env.Bins) != 2 {
		t.Fatalf("environment bins = %v, want both roles' tools", env.Bins)
	}
	roleOut, _, err := runCLI(t, "-C", dir, "setup", "--env", "main", "--role", "dev", "--root", root, "--json")
	if err != nil {
		t.Fatalf("setup --json --role dev: %v", err)
	}
	var role setupJSON
	if err := json.Unmarshal([]byte(roleOut), &role); err != nil {
		t.Fatalf("stdout is not JSON: %v\n%s", err, roleOut)
	}
	if role.Role != "dev" || len(role.Bins) != 1 || role.Bins[0] != env.Bins[0] {
		t.Fatalf("role bins = %v, want only the dev tool %s", role.Bins, env.Bins[0])
	}
}
