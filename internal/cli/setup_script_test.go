package cli_test

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	goruntime "runtime"
	"strings"
	"sync/atomic"
	"testing"
)

// factory setup --env without --role or --agent lists the environment's bin directories, as JSON
// with --json and one per line without it.
func TestSetupPrintsTheEnvironmentBinDirs(t *testing.T) {
	dir, _ := setupFactory(t)
	root := t.TempDir()
	out, _, err := runCLI(t, "-C", dir, "setup", "--env", "main", "--root", root, "--json")
	if err != nil {
		t.Fatalf("setup --json: %v", err)
	}
	var got struct {
		BinDirs []string `json:"bin_dirs"`
	}
	if err := json.Unmarshal([]byte(out), &got); err != nil {
		t.Fatalf("setup --json output %q: %v", out, err)
	}
	if len(got.BinDirs) != 1 || filepath.Dir(installedHello(t, root)[0]) != got.BinDirs[0] {
		t.Fatalf("bin_dirs = %v, want the bin tool's directory", got.BinDirs)
	}
	out, _, err = runCLI(t, "-C", dir, "setup", "--env", "main", "--root", root, "--offline")
	if err != nil || out != got.BinDirs[0]+"\n" {
		t.Fatalf("offline setup = %q, %v, want %s", out, err, got.BinDirs[0])
	}
}

// teamSetup is a definition pinned to engine 0.0.1 with the team setup script beside it, and a
// release server that serves this test binary as that engine.
type teamSetup struct {
	dir, cache, platform string
	release              *httptest.Server
	downloads            *atomic.Int32
}

func newTeamSetup(t *testing.T, digest string) teamSetup {
	t.Helper()
	dir, _ := setupFactory(t)
	scratch := t.TempDir()
	if _, _, err := runCLI(t, "-C", scratch, "init", "scratch"); err != nil {
		t.Fatalf("init: %v", err)
	}
	script, err := os.ReadFile(filepath.Join(scratch, "setup.sh"))
	if err != nil {
		t.Fatalf("factory init wrote no setup.sh: %v", err)
	}
	if err := os.WriteFile(filepath.Join(dir, "setup.sh"), script, 0o755); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(dir, "factory.yaml"), os.O_APPEND|os.O_WRONLY, 0)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("engine: 0.0.1\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()

	exe, err := os.Executable()
	if err != nil {
		t.Fatal(err)
	}
	bin, err := os.ReadFile(exe)
	if err != nil {
		t.Fatal(err)
	}
	if digest == "" {
		sum := sha256.Sum256(bin)
		digest = hex.EncodeToString(sum[:])
	}
	ts := teamSetup{dir: dir, cache: t.TempDir(), platform: goruntime.GOOS + "-" + goruntime.GOARCH, downloads: new(atomic.Int32)}
	asset := "/v0.0.1/factory-" + ts.platform
	ts.release = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		ts.downloads.Add(1)
		switch r.URL.Path {
		case asset:
			_, _ = w.Write(bin)
		case asset + ".sha256":
			_, _ = w.Write([]byte(digest + "  factory-" + ts.platform + "\n"))
		default:
			http.NotFound(w, r)
		}
	}))
	t.Cleanup(ts.release.Close)
	return ts
}

// run runs setup.sh with a clean HOME and cache and the given extra environment.
func (ts teamSetup) run(t *testing.T, env []string, args ...string) (string, error) {
	t.Helper()
	cmd := exec.Command("sh", append([]string{filepath.Join(ts.dir, "setup.sh")}, args...)...)
	cmd.Env = append([]string{
		"PATH=" + os.Getenv("PATH"),
		"HOME=" + t.TempDir(),
		"XDG_CACHE_HOME=" + ts.cache,
		"FACTORY_ENV=main",
		"FACTORY_RELEASE_URL=" + ts.release.URL + "/v0.0.1",
		"FACTORY_STATE=" + t.TempDir(),
		cliTestAsFactory + "=1",
	}, env...)
	out, err := cmd.Output()
	if ee, ok := err.(*exec.ExitError); ok {
		return string(out) + string(ee.Stderr), err
	}
	return string(out), err
}

func dirEntries(t *testing.T, dir string) []string {
	t.Helper()
	var names []string
	err := filepath.WalkDir(dir, func(p string, _ os.DirEntry, err error) error {
		names = append(names, p)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
	return names
}

// A clean target starts without a factory CLI: setup.sh downloads and verifies the pinned engine,
// installs the tools and runs the command with both on PATH. A second run reuses them with no
// download, offline too, and nothing lands in the definition directory.
func TestTeamSetupScriptStartsACleanTargetAndReusesItWarm(t *testing.T) {
	ts := newTeamSetup(t, "")
	before := dirEntries(t, ts.dir)
	out, err := ts.run(t, nil, "sh", "-c", "command -v factory; command -v hello")
	if err != nil {
		t.Fatalf("clean setup.sh: %v\n%s", err, out)
	}
	engineDir := filepath.Join(ts.cache, "factory", "engine", "0.0.1", ts.platform)
	lines := strings.Split(strings.TrimSpace(out), "\n")
	if len(lines) != 2 || lines[0] != filepath.Join(engineDir, "factory") || !strings.HasPrefix(lines[1], filepath.Join(ts.cache, "factory", "tools")) {
		t.Fatalf("command saw PATH entries %q, want the cached engine and tool", lines)
	}
	if ts.downloads.Load() == 0 {
		t.Fatal("clean setup.sh downloaded nothing")
	}

	ts.release.Close()
	for _, env := range [][]string{nil, {"FACTORY_OFFLINE=1"}} {
		out, err := ts.run(t, env)
		if err != nil {
			t.Fatalf("warm setup.sh %v: %v\n%s", env, err, out)
		}
		if want := engineDir + "\n" + filepath.Dir(lines[1]) + "\n"; out != want {
			t.Fatalf("warm setup.sh %v printed %q, want %q", env, out, want)
		}
	}
	if after := dirEntries(t, ts.dir); strings.Join(after, "\n") != strings.Join(before, "\n") {
		t.Fatalf("setup.sh wrote into the definition directory:\nbefore %v\nafter  %v", before, after)
	}
}

// A corrupt engine, an unsupported platform or a tool missing offline fails setup.sh before the
// agent command runs.
func TestTeamSetupScriptFailsBeforeAgentWork(t *testing.T) {
	const marker = "agent-ran"
	agent := []string{"sh", "-c", "touch " + marker}
	check := func(t *testing.T, ts teamSetup, env []string, want string) {
		t.Helper()
		out, err := ts.run(t, env, agent...)
		if err == nil || !strings.Contains(out, want) {
			t.Fatalf("setup.sh = %v\n%s\nwant a failure naming %q", err, out, want)
		}
		if _, err := os.Stat(marker); err == nil {
			t.Fatal("the agent command ran")
		}
	}
	t.Chdir(t.TempDir())

	t.Run("corrupt binary", func(t *testing.T) {
		ts := newTeamSetup(t, strings.Repeat("0", 64))
		check(t, ts, nil, "does not match "+strings.Repeat("0", 64))
		if _, err := os.Stat(filepath.Join(ts.cache, "factory", "engine", "0.0.1", ts.platform, "factory")); err == nil {
			t.Fatal("a corrupt engine landed in the cache")
		}
	})
	t.Run("unsupported platform", func(t *testing.T) {
		fake := t.TempDir()
		if err := os.WriteFile(filepath.Join(fake, "uname"), []byte("#!/bin/sh\necho Plan9\n"), 0o755); err != nil {
			t.Fatal(err)
		}
		ts := newTeamSetup(t, "")
		check(t, ts, []string{"PATH=" + fake + string(os.PathListSeparator) + os.Getenv("PATH")}, "unsupported platform Plan9")
	})
	t.Run("missing offline tool", func(t *testing.T) {
		ts := newTeamSetup(t, "")
		if out, err := ts.run(t, nil); err != nil {
			t.Fatalf("warm up: %v\n%s", err, out)
		}
		if err := os.RemoveAll(filepath.Join(ts.cache, "factory", "tools")); err != nil {
			t.Fatal(err)
		}
		check(t, ts, []string{"FACTORY_OFFLINE=1"}, "tool bin is missing")
	})
	t.Run("missing offline engine", func(t *testing.T) {
		check(t, newTeamSetup(t, ""), []string{"FACTORY_OFFLINE=1"}, "engine 0.0.1")
	})
}
