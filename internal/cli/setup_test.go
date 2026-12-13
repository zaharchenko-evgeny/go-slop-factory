package cli_test

import (
	"crypto/sha256"
	"encoding/hex"
	"fmt"
	"os"
	"path/filepath"
	goruntime "runtime"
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
