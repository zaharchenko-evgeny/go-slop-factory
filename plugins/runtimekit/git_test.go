package runtimekit

import (
	"context"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func TestGitIdentityEnvPrecedence(t *testing.T) {
	ctx := context.Background()
	mapEnv := func(m map[string]string) func(string) string {
		return func(k string) string { return m[k] }
	}
	mapGit := func(m map[string]string, calls *int) func(context.Context, string, string) string {
		return func(_ context.Context, _, k string) string {
			if calls != nil {
				*calls++
			}
			return m[k]
		}
	}

	t.Run("configured defaults.git wins over host env and git config", func(t *testing.T) {
		var calls int
		got := gitIdentityEnv(ctx, "",
			GitIdentity{Name: "Bot", Email: "bot@example.com"},
			mapEnv(map[string]string{"GIT_AUTHOR_NAME": "Host", "GIT_AUTHOR_EMAIL": "host@example.com"}),
			mapGit(map[string]string{"user.name": "Local", "user.email": "local@example.com"}, &calls),
		)
		want := map[string]string{
			"GIT_AUTHOR_NAME": "Bot", "GIT_AUTHOR_EMAIL": "bot@example.com",
			"GIT_COMMITTER_NAME": "Bot", "GIT_COMMITTER_EMAIL": "bot@example.com",
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
		if calls != 0 {
			t.Fatalf("gitConfig called %d times when defaults.git set both fields", calls)
		}
	})

	t.Run("partial defaults.git falls back per field", func(t *testing.T) {
		got := gitIdentityEnv(ctx, "",
			GitIdentity{Name: "Bot"},
			mapEnv(nil),
			mapGit(map[string]string{"user.name": "Local", "user.email": "local@example.com"}, nil),
		)
		want := map[string]string{
			"GIT_AUTHOR_NAME": "Bot", "GIT_AUTHOR_EMAIL": "local@example.com",
			"GIT_COMMITTER_NAME": "Bot", "GIT_COMMITTER_EMAIL": "local@example.com",
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("host env overrides git config per variable", func(t *testing.T) {
		got := gitIdentityEnv(ctx, "",
			GitIdentity{},
			mapEnv(map[string]string{"GIT_AUTHOR_NAME": "EnvAuthor"}),
			mapGit(map[string]string{"user.name": "Local", "user.email": "local@example.com"}, nil),
		)
		want := map[string]string{
			"GIT_AUTHOR_NAME": "EnvAuthor", "GIT_AUTHOR_EMAIL": "local@example.com",
			"GIT_COMMITTER_NAME": "Local", "GIT_COMMITTER_EMAIL": "local@example.com",
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})

	t.Run("falls back to factory identity when nothing is configured", func(t *testing.T) {
		got := gitIdentityEnv(ctx, "", GitIdentity{}, mapEnv(nil), mapGit(nil, nil))
		want := map[string]string{
			"GIT_AUTHOR_NAME": "factory", "GIT_AUTHOR_EMAIL": "factory@localhost",
			"GIT_COMMITTER_NAME": "factory", "GIT_COMMITTER_EMAIL": "factory@localhost",
		}
		if !reflect.DeepEqual(got, want) {
			t.Fatalf("got %v, want %v", got, want)
		}
	})
}

func TestGitIdentityEnvReadsRealGitConfig(t *testing.T) {
	for _, k := range []string{"GIT_AUTHOR_NAME", "GIT_AUTHOR_EMAIL", "GIT_COMMITTER_NAME", "GIT_COMMITTER_EMAIL"} {
		t.Setenv(k, "")
	}
	t.Setenv("GIT_CONFIG_NOSYSTEM", "1")
	globalCfg := filepath.Join(t.TempDir(), "gitconfig")
	if err := os.WriteFile(globalCfg, []byte("[user]\n\tname = Global User\n\temail = global@example.com\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	t.Setenv("GIT_CONFIG_GLOBAL", globalCfg)

	// Outside any repo, reads global git config.
	plainDir := t.TempDir()
	t.Setenv("GIT_CEILING_DIRECTORIES", filepath.Dir(plainDir))
	got := GitIdentityEnv(context.Background(), plainDir, GitIdentity{})
	if got["GIT_AUTHOR_NAME"] != "Global User" || got["GIT_AUTHOR_EMAIL"] != "global@example.com" ||
		got["GIT_COMMITTER_NAME"] != "Global User" || got["GIT_COMMITTER_EMAIL"] != "global@example.com" {
		t.Fatalf("global git config: got %v", got)
	}

	// Inside a repo with local user config, repo config overrides global config.
	repoDir := t.TempDir()
	for _, args := range [][]string{
		{"init", "-q"},
		{"config", "user.name", "Repo User"},
		{"config", "user.email", "repo@example.com"},
	} {
		cmd := exec.Command("git", args...)
		cmd.Dir = repoDir
		if out, err := cmd.CombinedOutput(); err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
	}
	got = GitIdentityEnv(context.Background(), repoDir, GitIdentity{})
	if got["GIT_AUTHOR_NAME"] != "Repo User" || got["GIT_AUTHOR_EMAIL"] != "repo@example.com" {
		t.Fatalf("repo git config: got %v", got)
	}

	// When no global or repo config exists, falls back to factory identity.
	t.Setenv("GIT_CONFIG_GLOBAL", filepath.Join(t.TempDir(), "missing"))
	got = GitIdentityEnv(context.Background(), plainDir, GitIdentity{})
	if got["GIT_AUTHOR_NAME"] != "factory" || got["GIT_AUTHOR_EMAIL"] != "factory@localhost" {
		t.Fatalf("fallback identity: got %v", got)
	}
}

func TestConfigDecodesDefaultsGit(t *testing.T) {
	var fc core.FactoryConfig
	if err := yaml.Unmarshal([]byte(`
name: demo
defaults:
  git:
    name: Factory Bot
    email: bot@example.com
`), &fc); err != nil {
		t.Fatal(err)
	}
	d := Config(core.Definition{Factory: fc})
	want := GitIdentity{Name: "Factory Bot", Email: "bot@example.com"}
	if d.Defaults.Git != want {
		t.Fatalf("Defaults.Git = %+v, want %+v", d.Defaults.Git, want)
	}
}
