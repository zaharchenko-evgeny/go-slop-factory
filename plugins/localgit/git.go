package localgit

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

func git(ctx context.Context, dir string, args ...string) (string, error) {
	_, out, err := gitCode(ctx, dir, nil, args...)
	return out, err
}

// gitCode runs git and returns the exit code (-1 if it did not run) and stdout.
func gitCode(ctx context.Context, dir string, extra map[string]string, args ...string) (int, string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_TERMINAL_PROMPT=0")
	for k, v := range extra {
		cmd.Env = append(cmd.Env, k+"="+v)
	}
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	out := strings.TrimSpace(stdout.String())
	if err != nil {
		code := -1
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		}
		return code, out, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return 0, out, nil
}

func revParse(ctx context.Context, gitDir, branch string) (string, error) {
	return git(ctx, gitDir, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch+"^{commit}")
}

func isAncestor(ctx context.Context, gitDir, anc, desc string) (bool, error) {
	code, _, err := gitCode(ctx, gitDir, nil, "merge-base", "--is-ancestor", anc, desc)
	if code == 0 {
		return true, nil
	}
	if code == 1 {
		return false, nil
	}
	return false, err
}

// mergeTree returns the tree of merging b into a, or conflict=true.
func mergeTree(ctx context.Context, gitDir, a, b string) (tree string, conflict bool, err error) {
	code, out, err := gitCode(ctx, gitDir, nil, "merge-tree", "--write-tree", "--no-messages", a, b)
	switch code {
	case 0:
		return strings.SplitN(out, "\n", 2)[0], false, nil
	case 1:
		return "", true, nil
	}
	return "", false, err
}

func commit(ctx context.Context, dir, tree, msg string, parents ...string) (string, error) {
	args := []string{"commit-tree", tree, "-m", msg}
	for _, p := range parents {
		args = append(args, "-p", p)
	}
	_, out, err := gitCode(ctx, dir, runtimekit.GitIdentityEnv(ctx, dir, runtimekit.GitIdentity{}), args...)
	return out, err
}
