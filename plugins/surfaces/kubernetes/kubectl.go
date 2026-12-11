package kubernetes

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"
)

// Call is one kubectl invocation; Stdin feeds `apply -f -` and `exec -i`. A non-nil Stdout or Stderr
// receives that stream as it arrives instead of Result.
type Call struct {
	Args           []string
	Stdin          io.Reader
	Stdout, Stderr io.Writer
}

// Result is what one kubectl invocation printed. Code is its exit code when it ran and failed.
type Result struct {
	Stdout, Stderr string
	Code           int
}

// Runner runs `kubectl <args...>`. Tests inject a fake.
type Runner func(ctx context.Context, c Call) (Result, error)

// DefaultRunner shells out to the kubectl CLI.
func DefaultRunner(ctx context.Context, c Call) (Result, error) {
	cmd := exec.CommandContext(ctx, "kubectl", c.Args...)
	cmd.WaitDelay = 5 * time.Second
	cmd.Stdin = c.Stdin
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	if c.Stdout != nil {
		cmd.Stdout = c.Stdout
	}
	if c.Stderr != nil {
		cmd.Stderr = c.Stderr
	}
	err := cmd.Run()
	res := Result{Stdout: out.String(), Stderr: strings.TrimSpace(errb.String())}
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			res.Code = ee.ExitCode()
		}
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
