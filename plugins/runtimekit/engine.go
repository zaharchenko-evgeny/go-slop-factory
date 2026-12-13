package runtimekit

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"runtime"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// DefaultEngineRepo publishes the engine releases: the engine's own repository. A pin that names
// only a version takes its release image and downloads from here.
const DefaultEngineRepo = "zaharchenko-evgeny/go-slop-factory"

// EngineSpec pins the engine build a definition runs: the factory binary and the repository whose
// release publishes it.
type EngineSpec struct {
	Version string `yaml:"version" json:"version"`
	Repo    string `yaml:"repo,omitempty" json:"repo,omitempty"`
}

var (
	engineVersion = regexp.MustCompile(`^[0-9]+\.[0-9]+\.[0-9]+(-[0-9A-Za-z.-]+)?(\+[0-9A-Za-z.-]+)?$`)
	engineRepo    = regexp.MustCompile(`^(github\.com/)?[A-Za-z0-9._-]+/[A-Za-z0-9._-]+$`)
)

// UnmarshalYAML accepts the short form `engine: "0.2.0"` and the object form
// `engine: {version, repo}`, and rejects a version or repository that is not a release one. A pin
// without a repo takes DefaultEngineRepo.
func (e *EngineSpec) UnmarshalYAML(node *yaml.Node) error {
	if node.Kind == yaml.ScalarNode {
		*e = EngineSpec{}
		if err := node.Decode(&e.Version); err != nil {
			return err
		}
	} else {
		type plain EngineSpec
		var p plain
		if err := node.Decode(&p); err != nil {
			return err
		}
		*e = EngineSpec(p)
	}
	if e.Version == "" {
		return fmt.Errorf("engine.version is required: pin a release version like \"0.2.0\"")
	}
	if !engineVersion.MatchString(e.Version) {
		return fmt.Errorf("version %q is not a release version like \"0.2.0\"", e.Version)
	}
	if e.Repo != "" && !engineRepo.MatchString(e.Repo) {
		return fmt.Errorf("repo %q must be <owner>/<name>, optionally prefixed with github.com/", e.Repo)
	}
	if e.Repo == "" {
		e.Repo = DefaultEngineRepo
	}
	return nil
}

// EngineBinDir is where container executors mount EngineBinary, first on the agent's PATH.
const EngineBinDir = "/opt/factory/bin"

// FactoryLinuxBinEnv names an explicit host binary that stands in for a downloaded engine.
const FactoryLinuxBinEnv = "FACTORY_LINUX_BIN"

// engineReleaseURL is the download root of a pinned release; a test replaces it with a local server.
var engineReleaseURL = func(repo, version string) string {
	return "https://github.com/" + strings.TrimPrefix(repo, "github.com/") + "/releases/download/v" + version
}

// EngineCacheDir is where downloaded engines live: $XDG_CACHE_HOME/factory or ~/.cache/factory.
func EngineCacheDir() string {
	if dir := os.Getenv("XDG_CACHE_HOME"); dir != "" {
		return filepath.Join(dir, "factory")
	}
	home, err := os.UserHomeDir()
	if err != nil {
		return ""
	}
	return filepath.Join(home, ".cache", "factory")
}

// EnsureEngineBinary returns a host path of a linux/<arch> factory binary that a container
// executor mounts read-only at EngineBinDir/factory. On a Linux host with the same arch it is the
// running binary. Elsewhere it is the pinned release downloaded into
// <cacheDir>/engine/<version>/linux-<arch>/factory and verified against its .sha256 sidecar. An
// explicit FACTORY_LINUX_BIN overrides both.
func EnsureEngineBinary(ctx context.Context, engine EngineSpec, goos, goarch, cacheDir string) (string, error) {
	if p := os.Getenv(FactoryLinuxBinEnv); p != "" {
		if st, err := os.Stat(p); err != nil {
			return "", fmt.Errorf("%s %s is not a readable binary: %w", FactoryLinuxBinEnv, p, err)
		} else if st.IsDir() {
			return "", fmt.Errorf("%s %s is a directory, not a factory binary", FactoryLinuxBinEnv, p)
		}
		return p, nil
	}
	if goos == "linux" && goarch == runtime.GOARCH {
		if exe, err := os.Executable(); err == nil {
			return exe, nil
		}
	}
	if engine.Version == "" {
		return "", fmt.Errorf("a container run needs the engine binary: pin engine.version, or set %s to a linux/%s factory build", FactoryLinuxBinEnv, goarch)
	}
	if cacheDir == "" {
		return "", errors.New("ensure engine binary: no cache directory")
	}
	dir := filepath.Join(cacheDir, "engine", engine.Version, "linux-"+goarch)
	bin := filepath.Join(dir, "factory")
	if st, err := os.Stat(bin); err == nil && !st.IsDir() {
		return bin, nil
	}
	if err := downloadEngine(ctx, engine, goarch, dir, bin); err != nil {
		return "", err
	}
	return bin, nil
}

// downloadEngine fetches the release asset and its digest, verifies it and renames the temp file
// into place, so a failed or partial download never lands at bin.
func downloadEngine(ctx context.Context, engine EngineSpec, goarch, dir, bin string) error {
	base := engineReleaseURL(engine.Repo, engine.Version)
	name := "factory-linux-" + goarch
	sum, err := fetchBytes(ctx, base+"/"+name+".sha256", 4096)
	if err != nil {
		return fmt.Errorf("engine %s: read %s.sha256: %w", engine.Version, name, err)
	}
	fields := strings.Fields(string(sum))
	if len(fields) == 0 || len(fields[0]) != sha256.Size*2 {
		return fmt.Errorf("engine %s: %s.sha256 does not hold a sha256 digest", engine.Version, name)
	}
	want := strings.ToLower(fields[0])
	if err := os.MkdirAll(dir, 0o755); err != nil {
		return fmt.Errorf("engine %s: %w", engine.Version, err)
	}
	tmp, err := os.CreateTemp(dir, ".factory-*")
	if err != nil {
		return fmt.Errorf("engine %s: %w", engine.Version, err)
	}
	defer os.Remove(tmp.Name())
	h := sha256.New()
	n, err := fetchInto(ctx, base+"/"+name, io.MultiWriter(tmp, h))
	if cerr := tmp.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return fmt.Errorf("engine %s: download %s: %w", engine.Version, name, err)
	}
	if n == 0 {
		return fmt.Errorf("engine %s: %s is empty", engine.Version, name)
	}
	if got := hex.EncodeToString(h.Sum(nil)); got != want {
		return fmt.Errorf("engine %s: %s digest %s does not match %s", engine.Version, name, got, want)
	}
	if err := os.Chmod(tmp.Name(), 0o755); err != nil {
		return fmt.Errorf("engine %s: %w", engine.Version, err)
	}
	if err := os.Rename(tmp.Name(), bin); err != nil {
		return fmt.Errorf("engine %s: install %s: %w", engine.Version, bin, err)
	}
	return nil
}

// fetchInto streams url into w and returns the byte count.
func fetchInto(ctx context.Context, url string, w io.Writer) (int64, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, url, nil)
	if err != nil {
		return 0, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return 0, err
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		return 0, fmt.Errorf("GET %s: %s", url, resp.Status)
	}
	return io.Copy(w, resp.Body)
}

// fetchBytes reads at most limit bytes from url.
func fetchBytes(ctx context.Context, url string, limit int64) ([]byte, error) {
	var b strings.Builder
	if _, err := fetchInto(ctx, url, &limitedWriter{w: &b, n: limit + 1}); err != nil {
		return nil, err
	}
	if int64(b.Len()) > limit {
		return nil, fmt.Errorf("%s is larger than %d bytes", url, limit)
	}
	return []byte(b.String()), nil
}

// limitedWriter keeps the first n bytes and drops the rest.
type limitedWriter struct {
	w io.Writer
	n int64
}

func (l *limitedWriter) Write(p []byte) (int, error) {
	if l.n <= 0 {
		return len(p), nil
	}
	n := int64(len(p))
	if n > l.n {
		n = l.n
	}
	if _, err := l.w.Write(p[:n]); err != nil {
		return 0, err
	}
	l.n -= n
	return len(p), nil
}

// Owner is the GitHub owner of Repo, lowercased for an image reference.
func (e EngineSpec) Owner() string {
	owner, _, _ := strings.Cut(strings.TrimPrefix(e.Repo, "github.com/"), "/")
	return strings.ToLower(owner)
}

// Image is the orchestrator image of the pinned engine, ghcr.io/<owner>/factory:<version>; empty
// when Version or Repo is unset.
func (e EngineSpec) Image() string {
	if e.Version == "" || e.Owner() == "" {
		return ""
	}
	return "ghcr.io/" + e.Owner() + "/factory:" + e.Version
}

// EngineOf returns the engine section of fc, the build the definition pins. A definition without
// the section returns the zero spec.
func EngineOf(fc core.FactoryConfig) (EngineSpec, error) {
	var e EngineSpec
	if _, err := fc.Section(SectionEngine, &e); err != nil {
		return EngineSpec{}, err
	}
	return e, nil
}

// EngineDownloadHosts lists the hosts a run needs to download the pinned engine's release assets:
// github.com serves the release and redirects the asset to release-assets.githubusercontent.com.
// Empty when the definition pins no engine.
func EngineDownloadHosts(def core.Definition) []string {
	spec, err := EngineOf(def.Factory)
	if err != nil || spec.Version == "" {
		return nil
	}
	return []string{"github.com", "release-assets.githubusercontent.com"}
}
