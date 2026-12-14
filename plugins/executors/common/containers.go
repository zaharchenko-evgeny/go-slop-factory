package common

import (
	"context"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// IdleTarget is a stopped per-task target and when it went idle.
type IdleTarget struct {
	Name  string
	Since time.Time
}

// Containers implements runtimekit.ContainerExecutor once for every executor that keeps its
// checkout inside a container, pod or sandbox (a "target"). An executor embeds it and fills in
// the backend's few verbs; the git operations over the Container*Script helpers, task reuse and
// idle pruning, the double-start guard and active-target tracking live here.
//
// Start and Collect stay with the executor. It calls Begin before it starts a run and End when
// the run is collected, torn down or failed to start, and resolves the target a run executes in
// with Target.
type Containers struct {
	// Noun names a target in error messages: "container", "sandbox", "pod".
	Noun string
	// Name is the executor's name, and Image or Template describes what the target runs; Preflight
	// names both when the agent CLI is missing.
	Name     string
	Image    string
	Config   Config
	Book     *Book
	Checkout bool // ContainerCheckout
	Now      func() time.Time

	// DefinitionDir is the definition's path inside the target when it differs from the spec's host
	// path, which docker and docker-sandbox mount unchanged. The pod executor sets it.
	DefinitionDir string
	// SetupAvailable reports whether the target can run `factory setup` for a run. Nil means the
	// definition path is the only requirement. The pod executor sets it: without factory_image the
	// pod has no engine binary, and without the ConfigMap it has no definition.
	SetupAvailable func(spec runtimekit.WorkspaceSpec) bool
	// DefinitionAvailable reports whether the target sees the definition at all, which the
	// environment setup script needs but the engine binary does not. Nil means the definition path
	// is the only requirement. The pod executor sets it: a pod outside the orchestrator's namespace
	// never starts with the definition ConfigMap.
	DefinitionAvailable func(spec runtimekit.WorkspaceSpec) bool
	// Logf reports once that a target runs without tool setup. Nil means quiet.
	Logf func(format string, args ...any)

	// OwnName is the target of a run that does not reuse a task's target; TaskName is the
	// target of a task.
	OwnName  func(id core.RunID) string
	TaskName func(taskKey string) string

	// Shell runs a shell script in the target of ws's run and returns its stdout. withEnv asks for
	// the run's secrets to be in the script's environment.
	Shell func(ctx context.Context, ws runtimekit.Workspace, script string, withEnv bool) (string, error)
	// StopTarget idles a task target without losing its checkout. A missing target is not an error.
	StopTarget func(ctx context.Context, name string) error
	// DeleteTarget removes a target. A missing target is not an error.
	DeleteTarget func(ctx context.Context, name string) error
	// ListIdle lists this executor's idle task targets, leaving out those skip names.
	ListIdle func(ctx context.Context, skip func(name string) bool) ([]IdleTarget, error)
	// DeleteIfIdle removes a target only if it is still idle and reports whether it did.
	DeleteIfIdle func(ctx context.Context, name string) (bool, error)
	// CleanIdle reports whether an idle target can be deleted without losing work. Nil means the
	// executor cannot inspect an idle target, and EvictIdle then does nothing.
	CleanIdle func(ctx context.Context, name string) (bool, error)

	mu     sync.Mutex
	active map[core.RunID]struct{}
	skip   sync.Once
}

var _ runtimekit.ContainerExecutor = (*Containers)(nil)

func (c *Containers) ContainerCheckout() bool { return c.Checkout }
func (c *Containers) ReusesTask() bool        { return c.Config.Reuse }

// Reused reports whether the run executes in its task's shared target.
func (c *Containers) Reused(id core.RunID) bool {
	entry, ok := c.Book.Get(id)
	return ok && c.Config.ReusesSpec(entry.Spec)
}

// Target is the name of the target a run executes in: the task's when reused, else its own.
func (c *Containers) Target(id core.RunID) string {
	if entry, ok := c.Book.Get(id); ok && c.Config.ReusesSpec(entry.Spec) {
		return c.TaskName(entry.Spec.TaskKey)
	}
	return c.OwnName(id)
}

// Begin marks a run active and refuses a run that already is.
func (c *Containers) Begin(id core.RunID) error {
	c.mu.Lock()
	defer c.mu.Unlock()
	if _, ok := c.active[id]; ok {
		return fmt.Errorf("run %s is already running", id)
	}
	if c.active == nil {
		c.active = map[core.RunID]struct{}{}
	}
	c.active[id] = struct{}{}
	return nil
}

// End marks a run no longer active. It is safe to call more than once.
func (c *Containers) End(id core.RunID) {
	c.mu.Lock()
	delete(c.active, id)
	c.mu.Unlock()
}

// Active names the targets of the active runs other than exclude.
func (c *Containers) Active(exclude core.RunID) map[string]bool {
	c.mu.Lock()
	ids := make([]core.RunID, 0, len(c.active))
	for id := range c.active {
		if id != exclude {
			ids = append(ids, id)
		}
	}
	c.mu.Unlock()
	names := make(map[string]bool, len(ids))
	for _, id := range ids {
		names[c.Target(id)] = true
	}
	return names
}

// ContainerToolsRoot is where a container run installs its tools.
const ContainerToolsRoot = "/opt/factory/tools"

// ToolsDir is the host directory a run's tools live in, mounted at ContainerToolsRoot. A reused
// target is keyed by task, so its next run finds the markers its target was created with; any other
// target is keyed by run, so tearing one down leaves a task's other targets alone. It sits outside
// the host tools root so a key never lands on a tool's own directory.
func ToolsDir(spec runtimekit.WorkspaceSpec, cfg Config) string {
	key := string(spec.RunID)
	if cfg.ReusesSpec(spec) {
		key = spec.TaskKey
	}
	return filepath.Join(spec.StateDir, "container-tools", Sanitize(key))
}

// RemoveToolsDir deletes the host tools directory of a target that is gone, so agent CLIs do not
// pile up per run on disk.
func RemoveToolsDir(spec runtimekit.WorkspaceSpec, cfg Config) error {
	if err := os.RemoveAll(ToolsDir(spec, cfg)); err != nil {
		return fmt.Errorf("remove tools dir for task %s: %w", spec.TaskKey, err)
	}
	return nil
}

// EnsureToolsDir creates ToolsDir writable by the user a container runs as, so the preflight can
// install tools there. A root-owned mount point from the image would refuse a non-root user.
func EnsureToolsDir(spec runtimekit.WorkspaceSpec, cfg Config) error {
	if err := os.MkdirAll(ToolsDir(spec, cfg), 0o755); err != nil {
		return fmt.Errorf("create tools dir for task %s: %w", spec.TaskKey, err)
	}
	return nil
}

// Preflight installs the run's tools in the target and checks that the agent CLI is on its PATH,
// so a missing CLI fails here with the target's image instead of as a shell error at exec time.
// Call it in Start after the checkout; the pod executor calls it before it applies the
// NetworkPolicy.
func (c *Containers) Preflight(ctx context.Context, ws runtimekit.Workspace, cmd runtimekit.AgentCmd) error {
	entry, ok := c.Book.Get(ws.RunID)
	if !ok {
		return fmt.Errorf("preflight: run %s was not prepared by executor %q", ws.RunID, c.Name)
	}
	setup, envSetup, check, err := c.preflightScripts(entry.Spec, ws, cmd)
	if err != nil {
		return fmt.Errorf("preflight %s %q of executor %q: %w", c.Noun, c.Image, c.Name, err)
	}
	// a target with no network must already carry the tools: name what it lacks instead of
	// failing on a download
	if setup != "" {
		if _, err := c.Shell(ctx, ws, setup, false); err != nil {
			return fmt.Errorf("install tools in %s %q of executor %q: %w", c.Noun, c.Image, c.Name, err)
		}
	}
	if envSetup != "" {
		// with the run's secrets: the script installs private modules and indexes, which the same
		// script in the sandbox template bake and a host checkout already reach
		if _, err := c.Shell(ctx, ws, envSetup, true); err != nil {
			return fmt.Errorf("run the environment setup script in %s %q of executor %q: %w", c.Noun, c.Image, c.Name, err)
		}
	}
	if _, err := c.Shell(ctx, ws, ToolsPathPrologue()+check, false); err != nil {
		return fmt.Errorf("agent CLI %q is not in %s %q of executor %q: %w", cmd.Binary, c.Noun, c.Image, c.Name, err)
	}
	return nil
}

// PreflightScript is the shell Preflight would run in a target, for an executor that starts the
// agent in one shell instead of execing into a running target. Docker's host checkout is that case.
// Every step exits the shell on failure, so a failed install or a missing CLI never reaches the agent.
func (c *Containers) PreflightScript(spec runtimekit.WorkspaceSpec, ws runtimekit.Workspace, cmd runtimekit.AgentCmd) string {
	setup, envSetup, check, err := c.preflightScripts(spec, ws, cmd)
	if err != nil {
		return "echo " + shQuote(err.Error()) + " >&2; exit 1"
	}
	script := ""
	for _, step := range []string{setup, envSetup} {
		if step != "" {
			script += step + " || exit 1; "
		}
	}
	// the glob must follow the install, or a tool the run installs this time is not on PATH
	return script + ToolsPathPrologue() + check
}

// preflightScripts returns the tool setup script, the environment setup script and the agent CLI
// check. Installing the tools needs the engine binary as well as the definition; the environment
// setup script needs only the definition, so the two are gated apart. A declared setup script whose
// definition the target does not mount is an error, never a silent skip.
func (c *Containers) preflightScripts(spec runtimekit.WorkspaceSpec, ws runtimekit.Workspace, cmd runtimekit.AgentCmd) (setup, envSetup, check string, err error) {
	def := spec.DefinitionDir
	if c.DefinitionDir != "" {
		def = c.DefinitionDir
	}
	if def != "" && (c.SetupAvailable == nil || c.SetupAvailable(spec)) {
		setup = setupToolsScript(spec, def, NetworkMode(spec, c.Config).Mode == "none")
	} else {
		c.skip.Do(func() {
			if c.Logf != nil {
				c.Logf("executor %q: a target has no engine binary or definition, so its tools are not installed; the image must carry them", c.Name)
			}
		})
	}
	check = c.binaryCheckScript(cmd.Binary)
	p := SetupScriptPath(def, spec)
	if p == "" {
		return setup, "", check, nil
	}
	if c.DefinitionAvailable != nil && !c.DefinitionAvailable(spec) {
		return "", "", "", fmt.Errorf("the environment setup script %q cannot run: this target has no definition mounted", spec.Environment.Setup)
	}
	return setup, SetupScript(ws.RootDir, p), check, nil
}

// setupToolsScript installs the run's tools in the target under ContainerToolsRoot. It is a no-op
// when every marker exists, and offline makes setup name a missing tool instead of downloading it.
func setupToolsScript(spec runtimekit.WorkspaceSpec, def string, offline bool) string {
	args := []string{EngineBinPath, "-C", def, "setup", "--env", spec.EnvironmentName, "--root", ContainerToolsRoot}
	if spec.RoleName != "" {
		args = append(args, "--role", spec.RoleName)
	}
	if spec.AgentName != "" {
		args = append(args, "--agent", spec.AgentName)
	}
	if offline {
		args = append(args, "--offline")
	}
	for i, a := range args {
		args[i] = shQuote(a)
	}
	return strings.Join(args, " ")
}

// binaryCheckScript fails the shell when the agent CLI is not on the PATH the agent itself will get,
// naming the binary, the target's image or template and the executor before it exits.
func (c *Containers) binaryCheckScript(binary string) string {
	msg := fmt.Sprintf("agent CLI %s is not in %s %q of executor %q", binary, c.Noun, c.Image, c.Name)
	return "command -v " + shQuote(binary) + " >/dev/null 2>&1 || { echo " + shQuote(msg) + " >&2; exit 1; }"
}

func (c *Containers) HeadSHA(ctx context.Context, ws runtimekit.Workspace) (string, error) {
	script := ContainerHeadSHAScript(ws)
	if script == "" {
		return "", nil
	}
	out, err := c.Shell(ctx, ws, script, false)
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(out), nil
}

func (c *Containers) HasUnpushedCommits(ctx context.Context, ws runtimekit.Workspace) (bool, error) {
	out, err := c.Shell(ctx, ws, ContainerHasUnpushedScript(ws), false)
	if err != nil {
		return false, fmt.Errorf("check unpushed commits in %s: %w", c.Noun, err)
	}
	return strings.TrimSpace(out) != "0", nil
}

func (c *Containers) VerifyHygiene(ctx context.Context, ws runtimekit.Workspace) error {
	detach := false
	if entry, ok := c.Book.Get(ws.RunID); ok {
		detach = entry.Spec.Detach
	}
	if _, err := c.Shell(ctx, ws, ContainerHygieneScript(ws, detach), false); err != nil {
		return fmt.Errorf("hygiene in %s: %w", c.Noun, err)
	}
	return nil
}

func (c *Containers) PushBranch(ctx context.Context, ws runtimekit.Workspace, branch string) (string, error) {
	if branch == "" {
		return "", errors.New("push branch: empty branch")
	}
	out, err := c.Shell(ctx, ws, ContainerPushScript(ws, branch), true)
	if err != nil {
		return "", fmt.Errorf("push %s from %s: %w", branch, c.Noun, err)
	}
	lines := strings.Split(strings.TrimSpace(out), "\n")
	return strings.TrimSpace(lines[len(lines)-1]), nil
}

// StopTask idles a reused task target without removing its checkout.
func (c *Containers) StopTask(ctx context.Context, taskKey string) error {
	if taskKey == "" {
		return nil
	}
	if err := c.StopTarget(ctx, c.TaskName(taskKey)); err != nil {
		return fmt.Errorf("stop task %s %s: %w", c.Noun, taskKey, err)
	}
	return nil
}

func (c *Containers) ReleaseTask(ctx context.Context, taskKey string) error {
	if taskKey == "" {
		return nil
	}
	return c.DeleteTarget(ctx, c.TaskName(taskKey))
}

// PruneIdle removes idle task targets that have been idle longer than reuse_ttl, except those of
// keepTaskKeys and those a run in this process uses.
func (c *Containers) PruneIdle(ctx context.Context, keepTaskKeys []string) (int, error) {
	ttl := c.Config.ReuseTTLDuration()
	if ttl <= 0 {
		return 0, nil
	}
	keep := make(map[string]bool, len(keepTaskKeys))
	for _, k := range keepTaskKeys {
		if k != "" {
			keep[strings.ToLower(c.TaskName(k))] = true
		}
	}
	skip := func(name string) bool { return keep[strings.ToLower(name)] || c.Active("")[name] }
	idle, err := c.ListIdle(ctx, skip)
	if err != nil {
		return 0, err
	}
	now := c.Now()
	pruned := 0
	var errs []error
	for _, t := range idle {
		// the active set is read again right before the delete: a run may have claimed the target since the listing
		if t.Since.IsZero() || now.Sub(t.Since) < ttl || skip(t.Name) {
			continue
		}
		removed, err := c.DeleteIfIdle(ctx, t.Name)
		if err != nil {
			errs = append(errs, err)
		}
		if removed {
			pruned++
		}
	}
	return pruned, errors.Join(errs...)
}

// EvictIdle deletes idle task targets oldest first and returns their names. It spares the targets
// of active runs and any target whose executor cannot confirm the workspace holds no unpushed
// work. The active set is read again right before each delete, so a target claimed since the
// listing is left alone.
func (c *Containers) EvictIdle(ctx context.Context) ([]string, error) {
	if c.CleanIdle == nil {
		return nil, nil
	}
	skip := func(name string) bool { return c.Active("")[name] }
	idle, err := c.ListIdle(ctx, skip)
	if err != nil {
		return nil, err
	}
	slices.SortFunc(idle, func(a, b IdleTarget) int { return a.Since.Compare(b.Since) })
	var evicted []string
	var errs []error
	for _, t := range idle {
		if t.Since.IsZero() || skip(t.Name) {
			continue
		}
		clean, err := c.CleanIdle(ctx, t.Name)
		if err != nil {
			errs = append(errs, err) // unknown is not clean: an uninspected target keeps its work
			continue
		}
		if !clean {
			continue
		}
		// the inspection runs an exec: a run may have claimed the target since it started
		if skip(t.Name) {
			continue
		}
		removed, err := c.DeleteIfIdle(ctx, t.Name)
		if err != nil {
			errs = append(errs, err)
			continue
		}
		if removed {
			evicted = append(evicted, t.Name)
		}
	}
	return evicted, errors.Join(errs...)
}
