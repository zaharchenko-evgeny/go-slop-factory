package runtimekit

import (
	"context"
	"io"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// ExecutorSurface is a Surface that runs agents through a local executor.
type ExecutorSurface interface {
	core.Surface
	// ExecutorName is the key in executors, or "" for the surface's built-in default.
	ExecutorName() string
	// DefaultExecutorType is the registered executor type used when ExecutorName is "".
	DefaultExecutorType() string
}

// SkillDirProvider is optionally implemented by an Agent that defines a conventional project-relative
// directory for installed skills.
type SkillDirProvider interface {
	SkillDir() string
}

// ToolProvider is optionally implemented by an Agent whose CLI is a tool of the run, so a team never
// installs it by hand. A tools entry with the same name replaces the default spec.
type ToolProvider interface {
	DefaultTool() (name string, spec ToolSpec)
}

// Caps declares what isolation and policy guarantees an Executor enforces.
type Caps struct {
	Isolation        string `json:"isolation"` // "host", "container", "microvm"
	NetworkPolicy    bool   `json:"network_policy"`
	RestoreWorkspace bool   `json:"restore_workspace,omitempty"`
	ReadOnlyMount    bool   `json:"read_only_mount"`
	// Relay: the executor carries the socket of the run (ServeRun) into the target, where the agent
	// reaches neither the state of the factory nor its tracker, so the driver applies its reports.
	Relay bool `json:"relay,omitempty"`
}

// IsolationRank orders the isolation tiers host < container < microvm; empty is host. Any other
// value is 0.
func IsolationRank(level string) int {
	switch level {
	case "", "host":
		return 1
	case "container":
		return 2
	case "microvm":
		return 3
	default:
		return 0
	}
}

// WorkspaceSpec describes the multi-repo workspace to prepare for one run.
type WorkspaceSpec struct {
	FactoryName     string
	RunID           core.RunID
	EnvironmentName string
	Environment     core.EnvironmentSpec
	Branch          string
	Restore         bool // require the existing workspace
	Detach          bool // detach even the writable repo so concurrent read-only nodes never lock the branch
	StateDir        string
	WorkDirRoot     string
	TaskKey         string // stable per-task key ("<env>-<task>") for optional container/workspace reuse
	TaskRoot        string // host directory mounted once for reused task containers (holds per-run cfg/skills)
	SkillsDir       string
	ConfigDir       string
	DefinitionDir   string    // host path of the definition, mounted read-only at the same path
	Resolved        *Resolved // the run's resolved inputs, so no target re-reads the definition
	EngineBinary    string    // host path of a linux/<arch> factory binary for container executors
	AgentName       string    // agent of the run, so a container target installs its tools and CLI
	Tools           []Tool    // the environment's tool union (defaults, environment and agent tools), which a
	// container image bakes; only the agent's default tool stays in the run-time preflight
}

// Workspace is a prepared multi-repo execution directory managed by an Executor.
type Workspace struct {
	RunID       core.RunID
	RootDir     string            // <worktree-root>/<factory>/<run-id>
	WorkDir     string            // agent cwd (<RootDir>/<write-repo>, or <RootDir> when multiple repos are writable)
	WriteRepo   string            // name of the first writable repo (empty for read-only envs)
	WriteRepos  []string          // names of all writable repos, in declaration order
	RepoDirs    map[string]string // repo name -> path
	ReadOnlySet map[string]bool
	SkillsDir   string
	ConfigDir   string
	Meta        map[string]string // executor-specific metadata (e.g., container ID)
}

// WritableRepos returns the names of all writable repositories in the workspace.
func (w Workspace) WritableRepos() []string {
	if len(w.WriteRepos) > 0 {
		return w.WriteRepos
	}
	if w.WriteRepo != "" {
		return []string{w.WriteRepo}
	}
	return nil
}

// AgentCmd is the resolved command, environment, and prompt input for running an Agent.
type AgentCmd struct {
	Binary          string
	Args            []string
	Env             map[string]string
	WorkDir         string
	PromptFile      string
	ConfigFile      string
	SessionID       string
	SessionFromLine func([]byte) string
	Stdout          io.Writer
}

// AgentRunSpec holds everything an Agent harness adapter needs to build an AgentCmd.
type AgentRunSpec struct {
	RunID           core.RunID
	Node            string
	Model           string
	Reasoning       string
	TrackSession    bool
	SessionID       string
	ResumeSessionID string
	PromptText      string
	PromptFile      string
	WorkDir         string
	SkillsDir       string
	ConfigDir       string
	MCPs            map[string]LocalMCPBinding
	Env             map[string]string
	Settings        map[string]any
}

// RunHandle tracks a started run in an Executor.
type RunHandle struct {
	RunID      core.RunID
	ExternalID string // PID, container ID, or sandbox name
	StartedAt  time.Time
}

// RunOutput holds the collected exit status, logs and usage of a finished run.
type RunOutput struct {
	RunID    core.RunID
	State    core.RunState
	ExitCode int
	Stdout   string
	Stderr   string
	Usage    core.RunUsage
}

// Executor prepares isolated workspaces and runs agent commands inside them.
type Executor interface {
	Name() string
	Caps() Caps
	Prepare(ctx context.Context, spec WorkspaceSpec) (Workspace, error)
	Start(ctx context.Context, ws Workspace, cmd AgentCmd) (RunHandle, error)
	Collect(ctx context.Context, ws Workspace) (RunOutput, error)
	Stop(ctx context.Context, id core.RunID) error
	Teardown(ctx context.Context, id core.RunID) error
	List(ctx context.Context) ([]core.RunID, error)
}

// ContainerExecutor is optionally implemented by executors that check out repositories inside
// the container/microVM (no host git mirrors or host worktrees) and optionally reuse one
// container per task until ReleaseTask is called.
type ContainerExecutor interface {
	ContainerCheckout() bool
	ReusesTask() bool
	HeadSHA(ctx context.Context, ws Workspace) (string, error)
	HasUnpushedCommits(ctx context.Context, ws Workspace) (bool, error)
	// AheadOfBase reports whether HEAD of repo has commits its base branch lacks, pushed or not.
	AheadOfBase(ctx context.Context, ws Workspace, repo core.RepoSpec) (bool, error)
	VerifyHygiene(ctx context.Context, ws Workspace) error
	PushBranch(ctx context.Context, ws Workspace, branch string) (string, error)
	StopTask(ctx context.Context, taskKey string) error
	ReleaseTask(ctx context.Context, taskKey string) error
	PruneIdle(ctx context.Context, keepTaskKeys []string) (int, error)
	// EvictIdle frees capacity under pressure: it deletes idle task targets, oldest first, and
	// returns the targets it deleted. It never touches a target with an active run or one whose
	// workspace still holds work.
	EvictIdle(ctx context.Context) ([]string, error)
}

// Agent translates a neutral AgentRunSpec into a harness-specific CLI command and config files.
type Agent interface {
	Name() string
	BuildCommand(spec AgentRunSpec) (AgentCmd, error)
}

// UsageParser is optionally implemented by an Agent that extracts token and dollar usage from RunOutput.
type UsageParser interface {
	ParseUsage(out RunOutput) (core.RunUsage, bool)
}

// ExecutorFactory constructs an Executor from its executors.<name> config.
type ExecutorFactory func(name string, cfg ExecutorConfig) (Executor, error)

// CapsMap renders executor Caps as ProviderDoc caps.
func CapsMap(c Caps) map[string]any {
	caps := map[string]any{"isolation": c.Isolation, "network_policy": c.NetworkPolicy, "read_only_mount": c.ReadOnlyMount}
	if c.RestoreWorkspace {
		caps["restore_workspace"] = true
	}
	return caps
}
