// Package kubekit holds what the kubernetes surface and the pod executor share: the kubectl
// runner, the not-found check, the DNS-1123 name rule, the object label contract and the
// definition ConfigMap.
package kubekit

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/base64"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"os"
	"os/exec"
	"path/filepath"
	"slices"
	"strings"
	"time"
	"unicode/utf8"
)

const (
	// LabelPartOf names the factory an object belongs to; LabelManagedBy marks it as ours.
	// `undeploy` of the kubernetes surface selects by both.
	LabelPartOf    = "app.kubernetes.io/part-of"
	LabelManagedBy = "app.kubernetes.io/managed-by"
	ManagedBy      = "go-slop-factory"

	// MaxNameLen is the DNS-1123 label limit.
	MaxNameLen = 63

	// DefinitionDir is where the definition ConfigMap is mounted, read-only.
	DefinitionDir = "/etc/factory/definition"
	// MaxDefinitionBytes is the ConfigMap size limit.
	MaxDefinitionBytes = 1 << 20
)

// DefinitionName is the ConfigMap that holds factory's definition.
func DefinitionName(factory string) string { return "factory-" + factory + "-definition" }

// ConfigMapItems maps definition files to ConfigMap keys, which allow no slash, and returns the
// volume items that map each key back to its relative path.
func ConfigMapItems(files map[string][]byte) (data, binary map[string]string, items []map[string]string, err error) {
	total := 0
	data, binary = map[string]string{}, map[string]string{}
	keys := map[string]string{}
	for _, p := range slices.Sorted(maps.Keys(files)) {
		total += len(files[p])
		key := strings.ReplaceAll(p, "/", "--")
		if other, dup := keys[key]; dup {
			return nil, nil, nil, fmt.Errorf("definition files %q and %q map to the same ConfigMap key %q", other, p, key)
		}
		keys[key] = p
		if utf8.Valid(files[p]) {
			data[key] = string(files[p])
		} else {
			binary[key] = base64.StdEncoding.EncodeToString(files[p])
		}
		items = append(items, map[string]string{"key": key, "path": p})
	}
	if total > MaxDefinitionBytes {
		return nil, nil, nil, fmt.Errorf("definition is %d bytes, above the %d byte ConfigMap limit: keep only the factory definition in the directory", total, MaxDefinitionBytes)
	}
	if len(files) == 0 {
		return nil, nil, nil, errors.New("definition has no files")
	}
	return data, binary, items, nil
}

// skipDirs are never part of the definition.
var skipDirs = map[string]bool{".git": true, "node_modules": true}

// CollectFiles reads the definition directory: every regular file, by slash-separated relative path.
// A ConfigMap mount links each top-level entry to its payload in "..data", so the mount is followed:
// a link inside the directory may be a nested directory. ".." names, the top-level ImagesKey and
// links that leave the directory or dangle are skipped.
func CollectFiles(dir string) (map[string][]byte, error) {
	root, err := filepath.EvalSymlinks(dir)
	if err != nil {
		return nil, fmt.Errorf("read definition %s: %w", dir, err)
	}
	files := map[string][]byte{}
	total := 0
	seen := map[string]bool{root: true}
	var walk func(real, rel string) error
	walk = func(real, rel string) error {
		entries, err := os.ReadDir(real)
		if err != nil {
			return err
		}
		for _, e := range entries {
			name := e.Name()
			if strings.HasPrefix(name, "..") || skipDirs[name] || (rel == "" && name == ImagesKey) {
				continue
			}
			target, err := filepath.EvalSymlinks(filepath.Join(real, name))
			if errors.Is(err, fs.ErrNotExist) {
				continue
			}
			if err != nil {
				return err
			}
			if !within(root, target) {
				continue
			}
			info, err := os.Stat(target)
			if err != nil {
				return err
			}
			path := filepath.Join(rel, name)
			if info.IsDir() {
				if seen[target] {
					continue
				}
				seen[target] = true
				if err := walk(target, path); err != nil {
					return err
				}
				continue
			}
			if !info.Mode().IsRegular() {
				continue
			}
			if total += int(info.Size()); total > MaxDefinitionBytes {
				return fmt.Errorf("definition directory %s is above the %d byte ConfigMap limit", dir, MaxDefinitionBytes)
			}
			b, err := os.ReadFile(target)
			if err != nil {
				return err
			}
			files[filepath.ToSlash(path)] = b
		}
		return nil
	}
	if err := walk(root, ""); err != nil {
		return nil, fmt.Errorf("read definition %s: %w", dir, err)
	}
	return files, nil
}

// within reports whether p is dir or below it.
func within(dir, p string) bool {
	rel, err := filepath.Rel(dir, p)
	return err == nil && rel != ".." && !strings.HasPrefix(rel, ".."+string(filepath.Separator))
}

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
