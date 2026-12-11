package runtimekit

import (
	"bytes"
	"cmp"
	"context"
	"os"
	"os/exec"
	"strings"
)

const (
	defaultGitName  = "factory"
	defaultGitEmail = "factory@localhost"
)

// GitIdentity configures the git author and committer name and email for runs.
// Empty fields fall back to the host's configured git identity.
type GitIdentity struct {
	Name  string `yaml:"name,omitempty" json:"name,omitempty"`
	Email string `yaml:"email,omitempty" json:"email,omitempty"`
}

// GitIdentityEnv resolves GIT_AUTHOR_NAME, GIT_AUTHOR_EMAIL, GIT_COMMITTER_NAME, and
// GIT_COMMITTER_EMAIL. Precedence per field:
//  1. cfg (defaults.git in factory.yaml)
//  2. host GIT_AUTHOR_* / GIT_COMMITTER_* environment variables
//  3. local git config (user.name / user.email) evaluated in dir
//  4. fallback "factory" / "factory@localhost" when nothing is configured
func GitIdentityEnv(ctx context.Context, dir string, cfg GitIdentity) map[string]string {
	return gitIdentityEnv(ctx, dir, cfg, os.Getenv, readGitConfig)
}

func gitIdentityEnv(
	ctx context.Context,
	dir string,
	cfg GitIdentity,
	getenv func(string) string,
	gitConfig func(context.Context, string, string) string,
) map[string]string {
	cfgName := strings.TrimSpace(cfg.Name)
	cfgEmail := strings.TrimSpace(cfg.Email)

	authorName := cmp.Or(cfgName, strings.TrimSpace(getenv("GIT_AUTHOR_NAME")))
	committerName := cmp.Or(cfgName, strings.TrimSpace(getenv("GIT_COMMITTER_NAME")))
	if authorName == "" || committerName == "" {
		localName := strings.TrimSpace(gitConfig(ctx, dir, "user.name"))
		authorName = cmp.Or(authorName, localName, defaultGitName)
		committerName = cmp.Or(committerName, localName, defaultGitName)
	}

	authorEmail := cmp.Or(cfgEmail, strings.TrimSpace(getenv("GIT_AUTHOR_EMAIL")))
	committerEmail := cmp.Or(cfgEmail, strings.TrimSpace(getenv("GIT_COMMITTER_EMAIL")))
	if authorEmail == "" || committerEmail == "" {
		localEmail := strings.TrimSpace(gitConfig(ctx, dir, "user.email"))
		authorEmail = cmp.Or(authorEmail, localEmail, defaultGitEmail)
		committerEmail = cmp.Or(committerEmail, localEmail, defaultGitEmail)
	}

	return map[string]string{
		"GIT_AUTHOR_NAME":     authorName,
		"GIT_AUTHOR_EMAIL":    authorEmail,
		"GIT_COMMITTER_NAME":  committerName,
		"GIT_COMMITTER_EMAIL": committerEmail,
	}
}

func readGitConfig(ctx context.Context, dir, key string) string {
	cmd := exec.CommandContext(ctx, "git", "config", "--get", key)
	if dir != "" {
		if st, err := os.Stat(dir); err == nil && st.IsDir() {
			cmd.Dir = dir
		}
	}
	if cmd.Dir == "" {
		cmd.Dir = os.TempDir()
	}
	for _, kv := range os.Environ() {
		if k, _, ok := strings.Cut(kv, "="); ok && (k == "GIT_DIR" || k == "GIT_WORK_TREE") {
			continue
		}
		cmd.Env = append(cmd.Env, kv)
	}
	var out bytes.Buffer
	cmd.Stdout = &out
	if err := cmd.Run(); err != nil {
		return ""
	}
	return strings.TrimSpace(out.String())
}
