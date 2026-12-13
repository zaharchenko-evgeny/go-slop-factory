// Package common holds helpers shared by the worktree, docker and docker-sandbox executors:
// workspace bookkeeping, log files, environment assembly and network policy resolution.
package common

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/workspacekit"
)

// Config holds the executors.<name> keys every built-in executor reads. Each executor's own
// config struct embeds it inline.
type Config struct {
	TimeoutSec int                `yaml:"timeout,omitempty"`
	Checkout   string             `yaml:"checkout,omitempty"`  // "host" (default) or "container"
	Reuse      bool               `yaml:"reuse,omitempty"`     // reuse one container per task (requires checkout: container)
	ReuseTTL   string             `yaml:"reuse_ttl,omitempty"` // prune stopped reused task containers idle for this long (requires reuse: true)
	Secrets    map[string]string  `yaml:"secrets,omitempty"`
	Env        []string           `yaml:"env,omitempty"`
	Network    core.NetworkPolicy `yaml:"network,omitempty"`
}

// ValidateCheckout validates Checkout, Reuse, and ReuseTTL settings.
func (c Config) ValidateCheckout() error {
	switch c.Checkout {
	case "", "host", "container":
	default:
		return fmt.Errorf("invalid checkout mode %q (want host or container)", c.Checkout)
	}
	if c.Reuse && c.Checkout != "container" {
		return errors.New("reuse requires checkout: container")
	}
	if c.ReuseTTL != "" {
		if !c.Reuse {
			return errors.New("reuse_ttl requires reuse: true")
		}
		d, err := time.ParseDuration(c.ReuseTTL)
		if err != nil {
			return fmt.Errorf("invalid reuse_ttl %q: %w", c.ReuseTTL, err)
		}
		if d <= 0 {
			return fmt.Errorf("reuse_ttl %q must be positive", c.ReuseTTL)
		}
	}
	return nil
}

// ReuseTTLDuration returns the parsed reuse_ttl duration, or 0 when unset.
func (c Config) ReuseTTLDuration() time.Duration {
	if c.ReuseTTL == "" {
		return 0
	}
	d, err := time.ParseDuration(c.ReuseTTL)
	if err != nil || d <= 0 {
		return 0
	}
	return d
}

// ContainerCheckout reports whether git checkouts live inside the container/sandbox.
func (c Config) ContainerCheckout() bool { return c.Checkout == "container" }

// ReusesSpec reports whether a run should reuse a persistent per-task container/sandbox.
// Read-only environments (no writable repo, such as intake/triage) have no branch or edits
// to preserve across stages, so their containers are torn down after each run.
func (c Config) ReusesSpec(spec runtimekit.WorkspaceSpec) bool {
	if !c.Reuse || spec.TaskKey == "" {
		return false
	}
	_, hasWrite := spec.Environment.WriteRepo()
	return hasWrite
}

// Entry is one prepared run: the spec it was prepared from and the resulting workspace.
type Entry struct {
	Spec runtimekit.WorkspaceSpec
	WS   runtimekit.Workspace
}

// Book prepares workspaces through workspace.Manager and remembers them by run id,
// so Teardown and log lookups work from a bare RunID.
type Book struct {
	mu      sync.Mutex
	entries map[core.RunID]*Entry
}

// ManagerFor returns a workspace manager for a (state dir, worktree root) pair. Managers keep no
// state; mirror lock files exclude each other across managers and processes.
func ManagerFor(stateDir, worktreeRoot string) *workspacekit.Manager {
	return workspacekit.New(statekit.NewStateDirAt(stateDir, ""), worktreeRoot)
}

// Manager returns the workspace manager that serves spec.
func Manager(spec runtimekit.WorkspaceSpec) *workspacekit.Manager {
	return ManagerFor(spec.StateDir, spec.WorkDirRoot)
}

// Prepare builds the multi-repo workspace and records it.
func (b *Book) Prepare(ctx context.Context, spec runtimekit.WorkspaceSpec) (runtimekit.Workspace, error) {
	if spec.StateDir == "" {
		return runtimekit.Workspace{}, fmt.Errorf("workspace spec for run %q has no state dir", spec.RunID)
	}
	ws, err := Manager(spec).Prepare(ctx, spec)
	if err != nil {
		return ws, err
	}
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.entries == nil {
		b.entries = map[core.RunID]*Entry{}
	}
	b.entries[spec.RunID] = &Entry{Spec: spec, WS: ws}
	return ws, nil
}

// Record stores a workspace entry prepared without host workspacekit (for container-local checkouts).
func (b *Book) Record(spec runtimekit.WorkspaceSpec, ws runtimekit.Workspace) {
	b.mu.Lock()
	defer b.mu.Unlock()
	if b.entries == nil {
		b.entries = map[core.RunID]*Entry{}
	}
	b.entries[spec.RunID] = &Entry{Spec: spec, WS: ws}
}

// Forget removes a recorded entry without tearing down any host worktree.
func (b *Book) Forget(id core.RunID) {
	b.mu.Lock()
	defer b.mu.Unlock()
	delete(b.entries, id)
}

// Get returns the recorded entry of a run.
func (b *Book) Get(id core.RunID) (Entry, bool) {
	b.mu.Lock()
	defer b.mu.Unlock()
	e, ok := b.entries[id]
	if !ok {
		return Entry{}, false
	}
	return *e, true
}

// IDs lists the recorded run ids in sorted order.
func (b *Book) IDs() []core.RunID {
	b.mu.Lock()
	defer b.mu.Unlock()
	out := make([]core.RunID, 0, len(b.entries))
	for id := range b.entries {
		out = append(out, id)
	}
	sort.Slice(out, func(i, j int) bool { return out[i] < out[j] })
	return out
}

// Teardown removes the run's workspace and forgets it. Unknown runs are a no-op.
func (b *Book) Teardown(ctx context.Context, id core.RunID) error {
	b.mu.Lock()
	e, ok := b.entries[id]
	delete(b.entries, id)
	b.mu.Unlock()
	if !ok {
		return nil
	}
	return Manager(e.Spec).Teardown(ctx, e.WS)
}

// LogPath is <state>/logs/<runID>/output.log.
func LogPath(stateDir string, id core.RunID) string {
	return filepath.Join(stateDir, "logs", string(id), "output.log")
}

// OpenLog creates the run's output.log (and its directory) for appending.
func OpenLog(stateDir string, id core.RunID) (*os.File, error) {
	p := LogPath(stateDir, id)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return nil, err
	}
	return os.OpenFile(p, os.O_CREATE|os.O_WRONLY|os.O_APPEND, 0o644)
}

// ReadOutcome loads outcome.json from outDir; a missing file yields (nil, nil).
func ReadOutcome(outDir string) (*core.OutcomeReport, error) {
	if outDir == "" {
		return nil, nil
	}
	r, err := runtimekit.ReadOutcome(outDir)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	return r, err
}

// SafeWriter serializes writes from several goroutines (stdout and stderr share one log file).
type SafeWriter struct {
	mu sync.Mutex
	w  interface{ Write([]byte) (int, error) }
}

// NewSafeWriter wraps w.
func NewSafeWriter(w interface{ Write([]byte) (int, error) }) *SafeWriter { return &SafeWriter{w: w} }

func (s *SafeWriter) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.w.Write(p)
}

// LimitedBuffer keeps at most Max bytes (the head) and drops the rest.
type LimitedBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
	Max int
}

func (l *LimitedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	if room := l.Max - l.buf.Len(); room > 0 {
		l.buf.Write(p[:min(room, len(p))])
	}
	return len(p), nil
}

// String returns the captured text.
func (l *LimitedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.buf.String()
}

// ExplicitEnv is the environment an executor adds on purpose: cfg.Env pass-through entries
// ("NAME" copies the host value, "NAME=value" sets it), cfg.Secrets (NAME -> host variable),
// then the agent command's own env, which wins.
func ExplicitEnv(cfg Config, cmd runtimekit.AgentCmd, getenv func(string) string) map[string]string {
	out := map[string]string{}
	for _, e := range cfg.Env {
		if k, v, ok := strings.Cut(e, "="); ok {
			out[k] = v
		} else if v := getenv(e); v != "" {
			out[e] = v
		}
	}
	for name, hostVar := range cfg.Secrets {
		if hostVar == "" {
			hostVar = name
		}
		if v := getenv(hostVar); v != "" {
			out[name] = v
		}
	}
	for k, v := range cmd.Env {
		out[k] = v
	}
	return out
}

var hostPass = map[string]bool{
	"PATH": true, "HOME": true, "USER": true, "LOGNAME": true, "SHELL": true,
	"TMPDIR": true, "TERM": true, "LANG": true, "TZ": true,
}

// HostEnv is the filtered host environment a host executor hands to the agent: a short
// allowlist of harmless variables, nothing else.
func HostEnv(environ []string) map[string]string {
	out := map[string]string{}
	for _, kv := range environ {
		k, v, ok := strings.Cut(kv, "=")
		if ok && (hostPass[k] || strings.HasPrefix(k, "LC_")) {
			out[k] = v
		}
	}
	return out
}

// PrependPath puts dirs (an os.PathListSeparator list) in front of path.
func PrependPath(dirs, path string) string {
	switch {
	case dirs == "":
		return path
	case path == "":
		return dirs
	}
	return dirs + string(os.PathListSeparator) + path
}

// FormatEnv renders a map as sorted KEY=VALUE entries.
func FormatEnv(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k, v := range m {
		out = append(out, k+"="+v)
	}
	sort.Strings(out)
	return out
}

// NetworkMode resolves the effective policy: the environment's wins, else the executor's.
func NetworkMode(spec runtimekit.WorkspaceSpec, cfg Config) core.NetworkPolicy {
	if spec.Environment.Network.Mode != "" {
		return spec.Environment.Network
	}
	return cfg.Network
}

// Sanitize makes s safe for container and sandbox names.
func Sanitize(s string) string {
	var b strings.Builder
	for _, r := range s {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '-', r == '_':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	return b.String()
}

// EngineBinPath is where docker and docker-sandbox mount spec.EngineBinary, first on the agent's PATH.
const EngineBinPath = runtimekit.EngineBinDir + "/factory"

// ContainerToolsRoot is where a container run installs its tools.
const ContainerToolsRoot = "/opt/factory/tools"

// ToolsDir is the host directory a run's tools live in, mounted at ContainerToolsRoot. It is keyed
// by task, so a reused target keeps the tools its container was created with.
func ToolsDir(spec runtimekit.WorkspaceSpec) string {
	key := spec.TaskKey
	if key == "" {
		key = string(spec.RunID)
	}
	return filepath.Join(spec.StateDir, "tools", Sanitize(key))
}

// EnsureToolsDir creates ToolsDir writable by the user a container runs as, so the preflight can
// install tools there. A root-owned mount point from the image would refuse a non-root user.
func EnsureToolsDir(spec runtimekit.WorkspaceSpec) error {
	if err := os.MkdirAll(ToolsDir(spec), 0o755); err != nil {
		return fmt.Errorf("create tools dir for task %s: %w", spec.TaskKey, err)
	}
	return nil
}

// RepoMount is one host path to expose to a container.
type RepoMount struct {
	Path     string
	Target   string // container path; empty means Path
	ReadOnly bool
}

// Mounts returns every repo dir (writable :rw, siblings read-only) plus out, skills and config dirs
// and the definition, read-only at its host path.
func Mounts(spec runtimekit.WorkspaceSpec, ws runtimekit.Workspace) []RepoMount {
	names := make([]string, 0, len(ws.RepoDirs))
	for n := range ws.RepoDirs {
		names = append(names, n)
	}
	sort.Strings(names)
	var out []RepoMount
	for _, n := range names {
		out = append(out, RepoMount{Path: ws.RepoDirs[n], ReadOnly: ws.ReadOnlySet[n]})
	}
	for _, p := range []string{ws.OutDir, ws.SkillsDir, ws.ConfigDir} {
		if p != "" {
			out = append(out, RepoMount{Path: p, ReadOnly: p == ws.SkillsDir || p == ws.ConfigDir})
		}
	}
	if spec.DefinitionDir != "" {
		out = append(out, RepoMount{Path: spec.DefinitionDir, ReadOnly: true})
	}
	if spec.EngineBinary != "" {
		out = append(out, RepoMount{Path: spec.EngineBinary, Target: EngineBinPath, ReadOnly: true})
	}
	out = append(out, RepoMount{Path: ToolsDir(spec), Target: ContainerToolsRoot})
	return out
}

// MirrorsDir is where git object stores of the worktrees live; containers need it for git to work.
func MirrorsDir(spec runtimekit.WorkspaceSpec) string {
	return statekit.NewStateDirAt(spec.StateDir, spec.FactoryName).MirrorsDir()
}

// WrapPrompt builds the command line that feeds promptFile to the agent's stdin without a pipe:
// sh -c 'exec "$@" < "$0"' <promptFile> <binary> <args...>. pathDir, when set, goes first on the
// container's PATH so the engine mounted there wins over anything the image ships.
func WrapPrompt(cmd runtimekit.AgentCmd, pathDir string) []string {
	return WrapPromptPre(cmd, pathDir, "")
}

// WrapPromptPre is WrapPrompt with pre, a shell prologue, run in the same shell before the agent.
// Docker's host checkout has no exec channel, so it runs the preflight this way.
func WrapPromptPre(cmd runtimekit.AgentCmd, pathDir, pre string) []string {
	if pre != "" {
		pre += "; "
	}
	prologue := pre + PathPrologue(pathDir)
	if cmd.PromptFile == "" && prologue == "" {
		return append([]string{cmd.Binary}, cmd.Args...)
	}
	if cmd.PromptFile == "" {
		return append([]string{"sh", "-c", prologue + `exec "$0" "$@"`, cmd.Binary}, cmd.Args...)
	}
	return append([]string{"sh", "-c", prologue + `exec "$@" < "$0"`, cmd.PromptFile, cmd.Binary}, cmd.Args...)
}

// PathPrologue is the shell prefix that puts dir and every tool the preflight installed first on
// PATH, or "" when dir is empty.
func PathPrologue(dir string) string {
	if dir == "" {
		return ""
	}
	return ToolsPathPrologue() + "PATH=" + dir + `:"$PATH"; ` + ExportPath
}

// ToolsPathPrologue puts every installed tool's bin dir first on PATH. A tool's bin dir carries its
// spec hash, so the glob collects whichever version is installed.
func ToolsPathPrologue() string {
	return `for _d in ` + ContainerToolsRoot + `/*/*/bin; do [ -d "$_d" ] && PATH="$_d:$PATH"; done; `
}

// ExportPath ends a PATH prologue.
const ExportPath = "export PATH; "

// EnginePathDir is the directory a container run puts first on PATH, or "" when spec mounts no engine.
func EnginePathDir(spec runtimekit.WorkspaceSpec) string {
	if spec.EngineBinary == "" {
		return ""
	}
	return runtimekit.EngineBinDir
}
