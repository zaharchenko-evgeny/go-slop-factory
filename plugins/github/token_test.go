package github

import (
	"os"
	"path/filepath"
	"testing"
)

// fakeGh puts a stub `gh` on PATH that prints token and records how often it ran.
func fakeGh(t *testing.T, token string) string {
	t.Helper()
	dir := t.TempDir()
	marker := filepath.Join(dir, "calls")
	script := "#!/bin/sh\necho call >> " + marker + "\nprintf '%s\\n' '" + token + "'\n"
	if err := os.WriteFile(filepath.Join(dir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", dir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FACTORY_GITHUB_CACHE_DIR", t.TempDir())
	return marker
}

func TestEmptyTokenEnvFallsBackToGhCLI(t *testing.T) {
	t.Setenv("GH_TOKEN_EMPTY_TEST", "")
	marker := fakeGh(t, "tok-from-gh")

	c, err := newClient("", defaultURL, "GH_TOKEN_EMPTY_TEST", nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.Token != "tok-from-gh" {
		t.Fatalf("token = %q, want tok-from-gh", c.Token)
	}
	if _, err := os.Stat(marker); err != nil {
		t.Fatalf("gh was not consulted: %v", err)
	}
}

func TestCustomBaseURLNeverUsesGhCLI(t *testing.T) {
	t.Setenv("GH_TOKEN_EMPTY_TEST", "")
	marker := fakeGh(t, "tok-from-gh")

	c, err := newClient("https://ghe.example.com/api/v3", "https://default.example", "GH_TOKEN_EMPTY_TEST", nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.Token != "" {
		t.Fatalf("token = %q, want empty for a non-github.com host", c.Token)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("gh was consulted for a custom base URL")
	}
}

func TestExplicitTokenEnvWinsOverGhCLI(t *testing.T) {
	t.Setenv("GH_TOKEN_SET_TEST", "explicit")
	marker := fakeGh(t, "tok-from-gh")

	c, err := newClient("", defaultURL, "GH_TOKEN_SET_TEST", nil)
	if err != nil {
		t.Fatal(err)
	}
	if c.Token != "explicit" {
		t.Fatalf("token = %q, want explicit", c.Token)
	}
	if _, err := os.Stat(marker); err == nil {
		t.Fatal("gh was consulted even though the env var was set")
	}
}

func TestGHCLITokenResolvesPerWorkspaceRepo(t *testing.T) {
	ws := t.TempDir()
	repoDir := filepath.Join(ws, "harbor-infra")
	if err := os.MkdirAll(filepath.Join(repoDir, ".git"), 0o755); err != nil {
		t.Fatal(err)
	}
	binDir := t.TempDir()
	script := "#!/bin/sh\nprintf 'tok-%s\\n' \"$(basename \"$PWD\")\"\n"
	if err := os.WriteFile(filepath.Join(binDir, "gh"), []byte(script), 0o755); err != nil {
		t.Fatal(err)
	}
	t.Setenv("PATH", binDir+string(os.PathListSeparator)+os.Getenv("PATH"))
	t.Setenv("FACTORY_GITHUB_CACHE_DIR", t.TempDir())
	t.Setenv("GH_TOKEN_EMPTY_TEST", "")

	c, err := newClient("", defaultURL, "GH_TOKEN_EMPTY_TEST", nil)
	if err != nil {
		t.Fatal(err)
	}
	c.workspaceRoot = ws

	if got := c.tokenFor("/repos/JetBrains/harbor-infra/pulls?state=all", nil); got != "tok-harbor-infra" {
		t.Fatalf("REST repo token = %q, want tok-harbor-infra", got)
	}
	gql := map[string]any{"variables": map[string]any{"owner": "JetBrains", "name": "harbor-infra", "number": 391}}
	if got := c.tokenFor("/graphql", gql); got != "tok-harbor-infra" {
		t.Fatalf("GraphQL repo token = %q, want tok-harbor-infra", got)
	}
}
