package common

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"strings"
	"sync"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// imageDefinitionDir is where the build mounts the definition, only to run `factory setup`.
const imageDefinitionDir = "/run/factory/definition"

// DockerRunner runs `docker <args...>` and returns its trimmed stdout.
type DockerRunner func(ctx context.Context, args ...string) (string, error)

// ToolImageSpec is one per-environment image: the executor's base plus the environment's tools.
type ToolImageSpec struct {
	Factory       string            // factory name, part of the tag
	Env           string            // environment name, part of the tag and `factory setup --env`
	Base          string            // base image reference; a Dockerfile is built into its tag first
	Tools         []runtimekit.Tool // the environment's tool union
	Engine        string            // linux/<arch> factory binary, copied in only to run factory setup
	DefinitionDir string            // definition, mounted only to run factory setup
	Secrets       map[string]string // build secrets a script tool needs, name -> value
}

var secretNameRE = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// EnvToolImageSpec returns the tool image of a run's environment: its base plus the environment's
// tool union, with the executor's secrets as build secrets when a script tool needs them.
func EnvToolImageSpec(spec runtimekit.WorkspaceSpec, base string, cfg Config, getenv func(string) string) ToolImageSpec {
	out := ToolImageSpec{
		Factory: spec.FactoryName, Env: spec.EnvironmentName, Base: base, Tools: spec.Tools,
		Engine: spec.EngineBinary, DefinitionDir: spec.DefinitionDir,
	}
	if hasScriptTool(out.Tools) {
		out.Secrets = ExplicitEnv(Config{Secrets: cfg.Secrets}, runtimekit.AgentCmd{}, getenv)
	}
	return out
}

func hasScriptTool(tools []runtimekit.Tool) bool {
	for _, t := range tools {
		if t.Spec.Script != "" {
			return true
		}
	}
	return false
}

// ToolImageTag returns factory-<factory>-<env>:<hash>, the tag of the image that carries spec's
// tools, or "" when the union is empty. The hash covers the base reference, the tool specs and the
// names of the build secrets, never a secret value.
func ToolImageTag(spec ToolImageSpec) string {
	if len(spec.Tools) == 0 {
		return ""
	}
	repo := "factory-" + Sanitize(strings.ToLower(spec.Factory)) + "-" + Sanitize(strings.ToLower(spec.Env))
	return repo + ":" + toolImageHash(spec)
}

func toolImageHash(spec ToolImageSpec) string {
	h := sha256.New()
	fmt.Fprintf(h, "base=%s\ntools=%s\n", spec.Base, runtimekit.ToolsHash(spec.Tools))
	for _, name := range sortedKeys(spec.Secrets) {
		fmt.Fprintf(h, "secret=%s\n", name)
	}
	return hex.EncodeToString(h.Sum(nil))[:12]
}

// ToolImageBuilder builds a tool image once per tag and process, and reuses a tag an earlier
// process left in the daemon.
type ToolImageBuilder struct {
	run DockerRunner

	buildMu sync.Mutex
	mu      sync.Mutex
	known   map[string]bool
}

// NewToolImageBuilder returns a builder that shells out through run.
func NewToolImageBuilder(run DockerRunner) *ToolImageBuilder {
	return &ToolImageBuilder{run: run, known: map[string]bool{}}
}

// Has reports whether tag is already built, in this process or in the daemon.
func (b *ToolImageBuilder) Has(ctx context.Context, tag string) bool {
	if tag == "" {
		return false
	}
	if b.knownTag(tag) {
		return true
	}
	if _, err := b.run(ctx, "image", "inspect", "--format", "{{.Id}}", tag); err != nil {
		return false
	}
	b.mark(tag)
	return true
}

// Build returns the tag of the image that carries spec's tools, building it when neither this
// process nor the daemon has it, or "" when the environment has no tools.
func (b *ToolImageBuilder) Build(ctx context.Context, spec ToolImageSpec) (string, error) {
	tag := ToolImageTag(spec)
	if tag == "" {
		return "", nil
	}
	if err := validateToolImageSpec(spec); err != nil {
		return "", err
	}
	// one build per tag per process, also when two runs of the same environment start at once
	b.buildMu.Lock()
	defer b.buildMu.Unlock()
	if b.Has(ctx, tag) {
		return tag, nil
	}
	if err := b.build(ctx, spec, tag); err != nil {
		return "", err
	}
	b.mark(tag)
	return tag, nil
}

func (b *ToolImageBuilder) knownTag(tag string) bool {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.known[tag]
}

func (b *ToolImageBuilder) mark(tag string) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.known == nil {
		b.known = map[string]bool{}
	}
	b.known[tag] = true
}

func (b *ToolImageBuilder) build(ctx context.Context, spec ToolImageSpec, tag string) error {
	buildCtx, err := os.MkdirTemp("", "factory-toolimage-*")
	if err != nil {
		return fmt.Errorf("create tool image build context: %w", err)
	}
	defer os.RemoveAll(buildCtx)
	_ = os.Chmod(buildCtx, 0o755)
	// build secrets live outside the context, so no file the daemon receives holds a secret value
	secrets, err := os.MkdirTemp("", "factory-toolimage-secrets-*")
	if err != nil {
		return fmt.Errorf("create tool image secrets dir: %w", err)
	}
	defer os.RemoveAll(secrets)

	if err := copyFile(spec.Engine, filepath.Join(buildCtx, "factory"), 0o755); err != nil {
		return fmt.Errorf("copy engine binary into tool image context: %w", err)
	}
	if err := copyTree(spec.DefinitionDir, filepath.Join(buildCtx, "definition")); err != nil {
		return fmt.Errorf("copy definition into tool image context: %w", err)
	}
	dockerfile := filepath.Join(buildCtx, "Dockerfile")
	if err := os.WriteFile(dockerfile, []byte(toolDockerfile(spec)), 0o644); err != nil {
		return fmt.Errorf("write tool image Dockerfile: %w", err)
	}

	args := []string{"build", "-t", tag, "-f", dockerfile}
	for _, name := range sortedKeys(spec.Secrets) {
		path := filepath.Join(secrets, name)
		if err := os.WriteFile(path, []byte(spec.Secrets[name]), 0o600); err != nil {
			return fmt.Errorf("write build secret %s: %w", name, err)
		}
		args = append(args, "--secret", "id="+name+",src="+path)
	}
	if _, err := b.run(ctx, append(args, buildCtx)...); err != nil {
		return fmt.Errorf("build tool image %s: %w", tag, err)
	}
	return nil
}

// toolDockerfile is the generated Dockerfile: the base and one RUN that installs the union at
// ContainerToolsRoot. The engine binary and the definition are bind mounts of the build context, so
// no layer carries either, and no shell comes from YAML.
func toolDockerfile(spec ToolImageSpec) string {
	var b strings.Builder
	fmt.Fprintf(&b, "FROM %s\n", spec.Base)
	fmt.Fprintf(&b, "RUN --mount=type=bind,source=factory,target=%s", EngineBinPath)
	b.WriteString(" --mount=type=bind,source=definition,target=" + imageDefinitionDir)
	for _, name := range sortedKeys(spec.Secrets) {
		b.WriteString(" --mount=type=secret,id=" + name)
	}
	b.WriteString(" \\\n    ")
	for _, name := range sortedKeys(spec.Secrets) {
		fmt.Fprintf(&b, "export %s=\"$(cat /run/secrets/%s)\"; ", name, name)
	}
	fmt.Fprintf(&b, "%s -C %s setup --env %s --root %s", EngineBinPath, imageDefinitionDir, shQuote(spec.Env), ContainerToolsRoot)
	fmt.Fprintf(&b, " && chmod -R a+rwX %s\n", ContainerToolsRoot)
	return b.String()
}

func validateToolImageSpec(spec ToolImageSpec) error {
	if strings.TrimSpace(spec.Base) == "" || strings.ContainsAny(spec.Base, " \t\r\n") {
		return fmt.Errorf("tool image %s: invalid base %q", ToolImageTag(spec), spec.Base)
	}
	if spec.Factory == "" || spec.Env == "" {
		return errors.New("tool image: factory and environment names are required")
	}
	if spec.Engine == "" {
		return fmt.Errorf("tool image %s: no linux engine binary; set engine or FACTORY_LINUX_BIN", ToolImageTag(spec))
	}
	if spec.DefinitionDir == "" {
		return fmt.Errorf("tool image %s: no definition dir", ToolImageTag(spec))
	}
	for name := range spec.Secrets {
		if !secretNameRE.MatchString(name) {
			return fmt.Errorf("tool image %s: secret %q is not an environment variable name", ToolImageTag(spec), name)
		}
	}
	return nil
}

// BuildContextHash returns the hash of a Dockerfile's build context, so an image built from it gets
// a tag that changes with every change of the files the build sees.
func BuildContextHash(dockerfilePath string) (string, error) {
	ctxDir := filepath.Dir(dockerfilePath)
	type fileEntry struct {
		rel  string
		path string
		mode fs.FileMode
	}
	var entries []fileEntry
	sawDockerfile := false
	cleanDF := filepath.Clean(dockerfilePath)

	err := filepath.WalkDir(ctxDir, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		if d.IsDir() {
			if p != ctxDir && d.Name() == ".git" {
				return filepath.SkipDir
			}
			return nil
		}
		if !d.Type().IsRegular() {
			return nil
		}
		rel, err := filepath.Rel(ctxDir, p)
		if err != nil {
			return err
		}
		if filepath.Clean(p) == cleanDF {
			sawDockerfile = true
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		entries = append(entries, fileEntry{rel: filepath.ToSlash(rel), path: p, mode: info.Mode()})
		return nil
	})
	if err != nil {
		return "", err
	}
	if !sawDockerfile {
		info, err := os.Stat(cleanDF)
		if err != nil {
			return "", err
		}
		entries = append(entries, fileEntry{rel: "__dockerfile__", path: cleanDF, mode: info.Mode()})
	}
	sort.Slice(entries, func(i, j int) bool { return entries[i].rel < entries[j].rel })

	h := sha256.New()
	for _, ent := range entries {
		fmt.Fprintf(h, "%s\x00%o\x00", ent.rel, ent.mode)
		f, err := os.Open(ent.path)
		if err != nil {
			return "", err
		}
		_, copyErr := io.Copy(h, f)
		_ = f.Close()
		if copyErr != nil {
			return "", copyErr
		}
		_, _ = h.Write([]byte{0})
	}
	return hex.EncodeToString(h.Sum(nil))[:12], nil
}

func sortedKeys(m map[string]string) []string {
	keys := make([]string, 0, len(m))
	for k := range m {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	return keys
}

func copyFile(src, dst string, mode fs.FileMode) error {
	in, err := os.Open(src)
	if err != nil {
		return err
	}
	defer in.Close()
	out, err := os.OpenFile(dst, os.O_WRONLY|os.O_CREATE|os.O_TRUNC, mode)
	if err != nil {
		return err
	}
	if _, err := io.Copy(out, in); err != nil {
		out.Close()
		return err
	}
	return out.Close()
}

// copyTree copies a definition into a build context. It skips .git, which the setup step never reads.
func copyTree(src, dst string) error {
	return filepath.WalkDir(src, func(p string, d fs.DirEntry, err error) error {
		if err != nil {
			return err
		}
		rel, err := filepath.Rel(src, p)
		if err != nil {
			return err
		}
		target := filepath.Join(dst, rel)
		if d.IsDir() {
			if d.Name() == ".git" {
				return filepath.SkipDir
			}
			return os.MkdirAll(target, 0o755)
		}
		if !d.Type().IsRegular() {
			return nil
		}
		info, err := d.Info()
		if err != nil {
			return err
		}
		return copyFile(p, target, info.Mode().Perm()|0o600)
	})
}
