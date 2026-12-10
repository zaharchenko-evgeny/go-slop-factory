package sandbox

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

var _ runtimekit.ContainerExecutor = (*Executor)(nil)

func validatePull(pull string) error {
	switch pull {
	case "", "always", "missing", "never":
		return nil
	default:
		return fmt.Errorf("invalid pull policy %q (want always, missing, or never)", pull)
	}
}

func defaultDockerRunner(ctx context.Context, args ...string) (Result, error) {
	cmd := exec.CommandContext(ctx, "docker", args...)
	var out, errb bytes.Buffer
	cmd.Stdout, cmd.Stderr = &out, &errb
	err := cmd.Run()
	res := Result{Stdout: strings.TrimSpace(out.String()), Stderr: strings.TrimSpace(errb.String())}
	if err != nil {
		res.ExitCode = -1
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			res.ExitCode = ee.ExitCode()
		}
		return res, fmt.Errorf("docker %s: %w: %s", strings.Join(args, " "), err, res.Stderr)
	}
	return res, nil
}

func templateFlags(tmpl, pull string) []string {
	var out []string
	if tmpl != "" {
		out = append(out, "--template", tmpl)
	}
	if pull != "" {
		out = append(out, "--pull", pull)
	}
	return out
}

// ensureBaseTemplate builds cfg.Dockerfile with docker and loads a content-addressed template
// into sbx when not already present, or returns cfg.Template / "" if none is configured.
func (e *Executor) ensureBaseTemplate(ctx context.Context) (tmpl, pull string, err error) {
	if e.cfg.Template != "" {
		return e.cfg.Template, e.cfg.Pull, nil
	}
	if e.cfg.Dockerfile == "" {
		return "", e.cfg.Pull, nil
	}
	e.baseMu.Lock()
	defer e.baseMu.Unlock()

	df, err := filepath.Abs(e.cfg.Dockerfile)
	if err != nil {
		return "", "", err
	}
	hash12, err := hashBuildContext(df)
	if err != nil {
		return "", "", fmt.Errorf("hash sandbox dockerfile %s: %w", df, err)
	}
	baseRepo := "factory-" + common.Sanitize(strings.ToLower(e.name))
	baseTag := baseRepo + ":" + hash12
	pull = e.cfg.Pull
	if pull == "" {
		pull = "never"
	}

	e.mu.Lock()
	built := e.builtTag
	e.mu.Unlock()
	if built == baseTag {
		return baseTag, pull, nil
	}

	if templates, ok := e.listTemplates(ctx); ok {
		for _, t := range templates {
			if repoMatches(t.Repository, baseRepo) && t.Tag == hash12 {
				e.mu.Lock()
				e.builtTag = baseTag
				e.mu.Unlock()
				return baseTag, pull, nil
			}
		}
	}

	if _, err := e.docker(ctx, "build", "-t", baseTag, "-f", df, filepath.Dir(df)); err != nil {
		return "", "", fmt.Errorf("build sandbox dockerfile %s: %w", df, err)
	}
	tmp, err := os.CreateTemp("", "factory-sbx-template-*.tar")
	if err != nil {
		return "", "", fmt.Errorf("create template tar: %w", err)
	}
	tarPath := tmp.Name()
	_ = tmp.Close()
	defer os.Remove(tarPath)
	if _, err := e.docker(ctx, "image", "save", "-o", tarPath, baseTag); err != nil {
		return "", "", fmt.Errorf("save sandbox image %s: %w", baseTag, err)
	}
	if _, err := e.sbx(ctx, "template", "load", tarPath); err != nil {
		return "", "", fmt.Errorf("load sandbox template %s: %w", baseTag, err)
	}
	e.mu.Lock()
	e.builtTag = baseTag
	e.mu.Unlock()
	e.pruneOldTemplates(ctx, baseRepo, hash12)
	return baseTag, pull, nil
}

func (e *Executor) ContainerCheckout() bool { return e.cfg.ContainerCheckout() }
func (e *Executor) ReusesTask() bool        { return e.cfg.Reuse }

func (e *Executor) taskSandboxName(taskKey string) string {
	return e.prefix() + "task-" + common.Sanitize(taskKey)
}

func (e *Executor) targetSandboxName(id core.RunID) string {
	if entry, ok := e.book.Get(id); ok && e.cfg.ReusesSpec(entry.Spec) {
		return e.taskSandboxName(entry.Spec.TaskKey)
	}
	return e.sandboxName(id)
}

// authFiles lists cfg.AuthFiles (comma separated host paths), each mounted read-only.
func (e *Executor) authFiles() []string {
	var out []string
	for _, p := range strings.Split(e.cfg.AuthFiles, ",") {
		if p = strings.TrimSpace(p); p != "" {
			out = append(out, p)
		}
	}
	return out
}

// createArgs builds `sbx create`: the writable repo is the primary workspace, everything else
// is an extra path, read-only unless it must be written (out dir).
func (e *Executor) createArgs(entry common.Entry, ws runtimekit.Workspace, tmpl, pull string) []string {
	args := []string{"create", "--name", e.sandboxName(ws.RunID)}
	args = append(args, templateFlags(tmpl, pull)...)
	if e.cfg.CPUs > 0 {
		args = append(args, "--cpus", fmt.Sprint(e.cfg.CPUs))
	}
	if e.cfg.Memory != "" {
		args = append(args, "--memory", e.cfg.Memory)
	}
	args = append(args, "-e", "FACTORY_NAME="+e.name, "-e", "FACTORY_RUN="+string(ws.RunID))
	if m := common.NetworkMode(entry.Spec, e.cfg.Config).Mode; m == "none" {
		args = append(args, "--deny-network", "**")
	}
	args = append(args, agent)
	mounts := common.Mounts(ws)
	sortPrimary(mounts, ws.WorkDir)
	for _, m := range mounts {
		suffix := ""
		if m.ReadOnly {
			suffix = ":ro"
		}
		args = append(args, m.Path+suffix)
	}
	if len(ws.RepoDirs) > 0 {
		args = append(args, common.MirrorsDir(entry.Spec))
	}
	for _, f := range e.authFiles() {
		args = append(args, f+":ro")
	}
	return args
}

func sortPrimary(m []common.RepoMount, primary string) {
	for i := range m {
		if m[i].Path == primary {
			m[0], m[i] = m[i], m[0]
			return
		}
	}
}

func (e *Executor) createContainerArgs(name string, entry common.Entry, ws runtimekit.Workspace, tmpl, pull string) []string {
	args := []string{"create", "--name", name}
	args = append(args, templateFlags(tmpl, pull)...)
	if e.cfg.CPUs > 0 {
		args = append(args, "--cpus", fmt.Sprint(e.cfg.CPUs))
	}
	if e.cfg.Memory != "" {
		args = append(args, "--memory", e.cfg.Memory)
	}
	args = append(args, "-e", "FACTORY_NAME="+e.name, "-e", "FACTORY_RUN="+string(ws.RunID))
	if m := common.NetworkMode(entry.Spec, e.cfg.Config).Mode; m == "none" {
		args = append(args, "--deny-network", "**")
	}
	args = append(args, agent)
	for _, m := range common.ContainerMounts(entry.Spec, ws) {
		suffix := ""
		if m.ReadOnly {
			suffix = ":ro"
		}
		args = append(args, m.Path+suffix)
	}
	for _, f := range e.authFiles() {
		args = append(args, f+":ro")
	}
	return args
}

func (e *Executor) ensureSandbox(ctx context.Context, name string, entry common.Entry, ws runtimekit.Workspace, envFile string) (bool, error) {
	if e.cfg.ReusesSpec(entry.Spec) {
		if res, err := e.sbx(ctx, "ls", "-q"); err == nil {
			for _, line := range strings.Split(res.Stdout, "\n") {
				if strings.TrimSpace(line) == name {
					if _, perr := e.sbx(ctx, "exec", name, "true"); perr == nil {
						return false, nil
					}
					if ctx.Err() != nil {
						return false, ctx.Err()
					}
					_, _ = e.sbx(context.WithoutCancel(ctx), "rm", "-f", name)
					break
				}
			}
		}
	}
	tmpl, pull, err := e.ensureBaseTemplate(ctx)
	if err != nil {
		return false, err
	}
	if e.cfg.EnvTemplates {
		tmpl, pull, err = e.ensureEnvTemplate(ctx, tmpl, pull, entry, ws, envFile)
		if err != nil {
			return false, err
		}
	}
	var args []string
	if e.cfg.ContainerCheckout() {
		args = e.createContainerArgs(name, entry, ws, tmpl, pull)
	} else {
		args = e.createArgs(entry, ws, tmpl, pull)
	}
	if _, err := e.sbx(ctx, args...); err != nil {
		return false, err
	}
	if p := common.NetworkMode(entry.Spec, e.cfg.Config); p.Mode == "allowlist" && len(p.Allow) > 0 {
		if _, err := e.sbx(ctx, "policy", "allow", "network", "--sandbox", name, strings.Join(p.Allow, ",")); err != nil {
			_, _ = e.sbx(context.WithoutCancel(ctx), "rm", "-f", name)
			return false, err
		}
	}
	return true, nil
}

func (e *Executor) execShell(ctx context.Context, ws runtimekit.Workspace, envFile, script string) (Result, error) {
	name := e.targetSandboxName(ws.RunID)
	args := []string{"exec", name, "sh", "-c"}
	if envFile != "" {
		args = append(args, `. "$1" && shift && sh -c "$1"`, "sh", envFile, script)
	} else {
		args = append(args, script)
	}
	return e.sbx(ctx, args...)
}

func (e *Executor) envFileFor(ws runtimekit.Workspace) string {
	if ws.ConfigDir == "" {
		return ""
	}
	p := filepath.Join(ws.ConfigDir, "env.sh")
	if _, err := os.Stat(p); err == nil {
		return p
	}
	return ""
}

func (e *Executor) prepareContainerCheckout(ctx context.Context, created bool, entry common.Entry, ws runtimekit.Workspace, envFile string) error {
	if !e.cfg.ContainerCheckout() || len(entry.Spec.Environment.Repos) == 0 || (!created && entry.Spec.Restore) {
		return nil
	}
	_, err := e.execShell(ctx, ws, envFile, common.ContainerPrepareScript(entry.Spec, ws))
	if err != nil {
		return fmt.Errorf("checkout in sandbox: %w", err)
	}
	return nil
}

func (e *Executor) HeadSHA(ctx context.Context, ws runtimekit.Workspace) (string, error) {
	if ws.WorkDir == "" {
		return "", nil
	}
	res, err := e.execShell(ctx, ws, "", fmt.Sprintf("git -C %q rev-parse --verify --quiet HEAD || true", ws.WorkDir))
	if err != nil {
		return "", err
	}
	return strings.TrimSpace(res.Stdout), nil
}

func (e *Executor) HasUnpushedCommits(ctx context.Context, ws runtimekit.Workspace) (bool, error) {
	res, err := e.execShell(ctx, ws, "", common.ContainerHasUnpushedScript(ws))
	if err != nil {
		return false, fmt.Errorf("check unpushed commits in sandbox: %w", err)
	}
	return strings.TrimSpace(res.Stdout) != "0", nil
}

func (e *Executor) VerifyHygiene(ctx context.Context, ws runtimekit.Workspace) error {
	detach := false
	if entry, ok := e.book.Get(ws.RunID); ok {
		detach = entry.Spec.Detach
	}
	if _, err := e.execShell(ctx, ws, "", common.ContainerHygieneScript(ws, detach)); err != nil {
		return fmt.Errorf("hygiene in sandbox: %w", err)
	}
	return nil
}

func (e *Executor) PushBranch(ctx context.Context, ws runtimekit.Workspace, branch string) (string, error) {
	if branch == "" {
		return "", fmt.Errorf("push branch: empty branch")
	}
	res, err := e.execShell(ctx, ws, e.envFileFor(ws), common.ContainerPushScript(ws, branch))
	if err != nil {
		return "", fmt.Errorf("push %s from sandbox: %w", branch, err)
	}
	lines := strings.Split(strings.TrimSpace(res.Stdout), "\n")
	return strings.TrimSpace(lines[len(lines)-1]), nil
}

// StopTask stops a reused per-task sandbox without removing its disk state.
func (e *Executor) StopTask(ctx context.Context, taskKey string) error {
	if taskKey == "" {
		return nil
	}
	if _, err := e.sbx(ctx, "stop", e.taskSandboxName(taskKey)); err != nil && !isNoSuch(err) {
		return fmt.Errorf("stop task sandbox %s: %w", taskKey, err)
	}
	return nil
}

func (e *Executor) ReleaseTask(ctx context.Context, taskKey string) error {
	if taskKey == "" {
		return nil
	}
	if _, err := e.sbx(ctx, "rm", "-f", e.taskSandboxName(taskKey)); err != nil && !isNoSuch(err) {
		return err
	}
	return nil
}

// PruneIdle removes stopped per-task sandboxes of this executor that have been idle longer than
// reuse_ttl (excluding any taskKey in keepTaskKeys or active in this process), then prunes
// unreferenced template images if any sandbox was removed.
func (e *Executor) PruneIdle(ctx context.Context, keepTaskKeys []string) (int, error) {
	ttl := e.cfg.ReuseTTLDuration()
	if ttl <= 0 {
		return 0, nil
	}
	res, err := e.sbx(ctx, "ls", "--json")
	if err != nil {
		return 0, fmt.Errorf("prune idle sandboxes: list: %w", err)
	}
	raw := strings.TrimSpace(res.Stdout)
	if raw == "" {
		return 0, nil
	}
	var items []struct {
		Name       string    `json:"name"`
		Status     string    `json:"status"`
		LastUsedAt time.Time `json:"last_used_at"`
		CreatedAt  time.Time `json:"created_at"`
	}
	if err := json.Unmarshal([]byte(raw), &items); err != nil {
		return 0, fmt.Errorf("prune idle sandboxes: parse ls --json: %w", err)
	}
	keep := make(map[string]bool, len(keepTaskKeys))
	for _, k := range keepTaskKeys {
		if k != "" {
			keep[strings.ToLower(e.taskSandboxName(k))] = true
		}
	}
	taskPrefix := e.prefix() + "task-"
	now := e.nowTime()
	pruned := 0
	var errs []error
	for _, item := range items {
		if !strings.HasPrefix(item.Name, taskPrefix) || !strings.EqualFold(item.Status, "stopped") || keep[strings.ToLower(item.Name)] {
			continue
		}
		ts := item.LastUsedAt
		if ts.IsZero() {
			ts = item.CreatedAt
		}
		if ts.IsZero() || now.Sub(ts) < ttl || e.activeSandboxNames("")[item.Name] {
			continue
		}
		// Re-check live state right before forced rm so a concurrently restarted sandbox is skipped.
		ins, err := e.sbx(ctx, "inspect", "--json", item.Name)
		if err != nil {
			if !isNoSuch(err) {
				errs = append(errs, fmt.Errorf("prune idle sandbox %s: inspect: %w", item.Name, err))
			}
			continue
		}
		var detail struct {
			State string `json:"state"`
		}
		if err := json.Unmarshal([]byte(strings.TrimSpace(ins.Stdout)), &detail); err != nil {
			errs = append(errs, fmt.Errorf("prune idle sandbox %s: parse inspect: %w", item.Name, err))
			continue
		}
		if !strings.EqualFold(detail.State, "stopped") || e.activeSandboxNames("")[item.Name] {
			continue
		}
		if _, err := e.sbx(ctx, "rm", "-f", item.Name); err != nil {
			if !isNoSuch(err) {
				errs = append(errs, fmt.Errorf("prune idle sandbox %s: %w", item.Name, err))
			}
			continue
		}
		pruned++
	}
	if pruned > 0 {
		if _, err := e.sbx(ctx, "template", "prune", "--force"); err != nil {
			errs = append(errs, fmt.Errorf("prune unused sandbox templates: %w", err))
		}
	}
	return pruned, errors.Join(errs...)
}
