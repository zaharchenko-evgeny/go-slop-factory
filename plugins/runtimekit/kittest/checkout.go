// The checkout helpers of the fixture: bare repos to clone from, a test-owned git command and the
// YAML writer the fixture and other kittest suites share.
package kittest

import (
	"io"
	"io/fs"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"
)

// Git runs git in dir and returns its trimmed combined output.
func Git(tb testing.TB, dir string, args ...string) string {
	tb.Helper()
	out, err := gitOutput(dir, args...)
	if err != nil {
		tb.Fatalf("git %v in %s: %v\n%s", args, dir, err, out)
	}
	return out
}

// gitOutput runs git in dir and returns its trimmed combined output without failing a test, so a
// snapshot can report the error instead of the goroutine it runs in calling Fatalf.
func gitOutput(dir string, args ...string) (string, error) {
	cmd := exec.Command("git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t")
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

// BareRepo makes a bare repo named name under baseDir whose main branch holds a README, and
// returns the bare repo's path.
func BareRepo(tb testing.TB, baseDir, name string) string {
	tb.Helper()
	return SeedRepo(tb, baseDir, name, map[string]string{"README.md": name + " readme\n"})
}

// SeedRepo makes a bare repo named name under baseDir whose main branch holds files, and returns
// the bare repo's path.
func SeedRepo(tb testing.TB, baseDir, name string, files map[string]string) string {
	tb.Helper()
	seed, bare := filepath.Join(baseDir, name+"-seed"), filepath.Join(baseDir, name+".git")
	if err := os.MkdirAll(seed, 0o755); err != nil {
		tb.Fatal(err)
	}
	Git(tb, seed, "init", "-b", "main")
	for name, body := range files {
		if err := os.WriteFile(filepath.Join(seed, name), []byte(body), 0o644); err != nil {
			tb.Fatal(err)
		}
	}
	Git(tb, seed, "add", ".")
	Git(tb, seed, "commit", "-m", "init")
	Git(tb, baseDir, "clone", "--bare", seed, bare)
	return bare
}

// WriteYAML writes v as YAML to path, creating its directory.
func WriteYAML(tb testing.TB, path string, v any) {
	tb.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		tb.Fatal(err)
	}
	raw, err := yaml.Marshal(v)
	if err != nil {
		tb.Fatal(err)
	}
	if err := os.WriteFile(path, raw, 0o644); err != nil {
		tb.Fatal(err)
	}
}

func (f *Fixture) clone(bare, name string) string {
	f.T.Helper()
	dir := filepath.Join(f.Root, name)
	Git(f.T, f.Root, "clone", bare, dir)
	return dir
}

// fillTeam replaces the fixture placeholders in the team checkout's factory.yaml.
func (f *Fixture) fillTeam(path string, values map[string]string) {
	f.T.Helper()
	raw, err := os.ReadFile(path)
	if err != nil {
		f.T.Fatal(err)
	}
	out := string(raw)
	for from, to := range values {
		out = strings.ReplaceAll(out, from, to)
	}
	if err := os.WriteFile(path, []byte(out), 0o644); err != nil {
		f.T.Fatal(err)
	}
}

// copyEmbeddedDir copies one embedded tree into to, creating the directories it needs.
func copyEmbeddedDir(tb testing.TB, fsys fs.FS, from, to string) {
	tb.Helper()
	err := fs.WalkDir(fsys, from, func(path string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(from, path)
		if err != nil {
			return err
		}
		dst := filepath.Join(to, rel)
		if d.IsDir() {
			return os.MkdirAll(dst, 0o755)
		}
		raw, err := fsys.Open(path)
		if err != nil {
			return err
		}
		defer raw.Close()
		b, err := io.ReadAll(raw)
		if err != nil {
			return err
		}
		return os.WriteFile(dst, b, 0o644)
	})
	if err != nil {
		tb.Fatalf("copy %s: %v", from, err)
	}
}
