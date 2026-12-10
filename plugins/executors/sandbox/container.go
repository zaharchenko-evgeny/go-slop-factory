package sandbox

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"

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

func (e *Executor) ReleaseTask(ctx context.Context, taskKey string) error {
	if taskKey == "" {
		return nil
	}
	if _, err := e.sbx(ctx, "rm", "-f", e.taskSandboxName(taskKey)); err != nil && !isNoSuch(err) {
		return err
	}
	return nil
}
