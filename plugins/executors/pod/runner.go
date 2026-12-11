package pod

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"
)

// Call is one kubectl invocation. Stdin feeds `exec -i` and `create -f -`; a non-nil Stdout
// receives the raw output (tar streams, log follow) instead of Result.Stdout.
type Call struct {
	Args   []string
	Stdin  io.Reader
	Stdout io.Writer
}

// Result is what one kubectl invocation printed. Stdout stays empty when Call.Stdout was set.
type Result struct{ Stdout, Stderr string }

// Runner runs `kubectl <args...>`. Tests inject a fake.
type Runner func(ctx context.Context, c Call) (Result, error)

// DefaultRunner shells out to the kubectl CLI.
func DefaultRunner(ctx context.Context, c Call) (Result, error) {
	cmd := exec.CommandContext(ctx, "kubectl", c.Args...)
	cmd.WaitDelay = 5 * time.Second
	cmd.Stdin = c.Stdin
	var out, errb bytes.Buffer
	if c.Stdout != nil {
		cmd.Stdout = c.Stdout
	} else {
		cmd.Stdout = &out
	}
	cmd.Stderr = &errb
	err := cmd.Run()
	res := Result{Stdout: strings.TrimSpace(out.String()), Stderr: strings.TrimSpace(errb.String())}
	if err != nil {
		return res, fmt.Errorf("kubectl %s: %w: %s", strings.Join(c.Args, " "), err, res.Stderr)
	}
	return res, nil
}

func isNotFound(err error) bool {
	if err == nil {
		return false
	}
	m := err.Error()
	return strings.Contains(m, "NotFound") || strings.Contains(m, "not found")
}

func isAlreadyExists(err error) bool {
	return err != nil && strings.Contains(err.Error(), "AlreadyExists")
}
