// Package kubekit holds what the kubernetes surface and the pod executor share: the kubectl
// runner, the not-found check, the DNS-1123 name rule and the object label contract.
package kubekit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"os/exec"
	"strings"
	"time"
)

const (
	// LabelPartOf names the factory an object belongs to; LabelManagedBy marks it as ours.
	// `undeploy` of the kubernetes surface selects by both.
	LabelPartOf    = "app.kubernetes.io/part-of"
	LabelManagedBy = "app.kubernetes.io/managed-by"
	ManagedBy      = "go-slop-factory"

	// MaxNameLen is the DNS-1123 label limit.
	MaxNameLen = 63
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
	res := Result{Stdout: strings.TrimSpace(out.String()), Stderr: strings.TrimSpace(errb.String())}
	if err != nil {
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			res.Code = ee.ExitCode()
		}
		return res, fmt.Errorf("kubectl %s: %w: %s", strings.Join(c.Args, " "), err, res.Stderr)
	}
	return res, nil
}

// IsNotFound reports whether err is kubectl's NotFound answer.
func IsNotFound(err error) bool {
	if err == nil {
		return false
	}
	m := err.Error()
	return strings.Contains(m, "NotFound") || strings.Contains(m, "not found")
}

// ShortHash is the first 8 hex digits of the SHA-256 of s.
func ShortHash(s string) string {
	sum := sha256.Sum256([]byte(s))
	return hex.EncodeToString(sum[:])[:8]
}

// DNSName turns s into a DNS-1123 label of at most 63 characters. A lossy sanitize or a cut
// appends a hash of the original, so two different inputs never share a name.
func DNSName(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	clean := strings.Trim(b.String(), "-")
	if clean == s && len(clean) <= MaxNameLen && clean != "" {
		return clean
	}
	if clean == "" {
		clean = "x"
	}
	if len(clean) > MaxNameLen-9 {
		clean = strings.TrimRight(clean[:MaxNameLen-9], "-")
	}
	return clean + "-" + ShortHash(s)
}
