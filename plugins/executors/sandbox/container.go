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

func (e *Executor) templateFlags() []string {
	e.mu.Lock()
	built := e.builtTag
	e.mu.Unlock()
	tmpl := e.cfg.Template
	pull := e.cfg.Pull
	if tmpl == "" && built != "" {
		tmpl = built
		if pull == "" {
			pull = "never"
		}
	}
	var out []string
	if tmpl != "" {
		out = append(out, "--template", tmpl)
	}
	if pull != "" {
		out = append(out, "--pull", pull)
	}
	return out
}

// ensureTemplate builds cfg.Dockerfile with docker and loads it into sbx once when no explicit template is set.
func (e *Executor) ensureTemplate(ctx context.Context) error {
	if e.cfg.Template != "" || e.cfg.Dockerfile == "" {
		return nil
	}
	e.mu.Lock()
	defer e.mu.Unlock()
	if e.builtTag != "" {
		return nil
	}
	df, err := filepath.Abs(e.cfg.Dockerfile)
	if err != nil {
		return err
	}
	tag := "factory-" + common.Sanitize(strings.ToLower(e.name)) + ":latest"
	if _, err := e.docker(ctx, "build", "-t", tag, "-f", df, filepath.Dir(df)); err != nil {
		return fmt.Errorf("build sandbox dockerfile %s: %w", df, err)
	}
	tmp, err := os.CreateTemp("", "factory-sbx-template-*.tar")
	if err != nil {
		return fmt.Errorf("create template tar: %w", err)
	}
	tarPath := tmp.Name()
	_ = tmp.Close()
	defer os.Remove(tarPath)
	if _, err := e.docker(ctx, "image", "save", "-o", tarPath, tag); err != nil {
		return fmt.Errorf("save sandbox image %s: %w", tag, err)
	}
	if _, err := e.sbx(ctx, "template", "load", tarPath); err != nil {
		return fmt.Errorf("load sandbox template %s: %w", tag, err)
	}
	e.builtTag = tag
	return nil
}

func (e *Executor) ContainerCheckout() bool { return e.cfg.ContainerCheckout() }
func (e *Executor) ReusesTask() bool        { return e.cfg.Reuse }

func (e *Executor) taskSandboxName(taskKey string) string {
	return e.prefix() + "task-" + common.Sanitize(taskKey)
}

func (e *Executor) targetSandboxName(id core.RunID) string {
	if e.cfg.Reuse {
		if entry, ok := e.book.Get(id); ok && entry.Spec.TaskKey != "" {
			return e.taskSandboxName(entry.Spec.TaskKey)
		}
	}
	return e.sandboxName(id)
}

func (e *Executor) createContainerArgs(name string, entry common.Entry, ws runtimekit.Workspace) []string {
	args := []string{"create", "--name", name}
	args = append(args, e.templateFlags()...)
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

func (e *Executor) ensureSandbox(ctx context.Context, name string, entry common.Entry, ws runtimekit.Workspace) (bool, error) {
	if e.cfg.Reuse && entry.Spec.TaskKey != "" {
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
	if err := e.ensureTemplate(ctx); err != nil {
		return false, err
	}
	var args []string
	if e.cfg.ContainerCheckout() {
		args = e.createContainerArgs(name, entry, ws)
	} else {
		args = e.createArgs(entry, ws)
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

func (e *Executor) prepareContainerCheckout(ctx context.Context, entry common.Entry, ws runtimekit.Workspace, envFile string) error {
	if !e.cfg.ContainerCheckout() || len(entry.Spec.Environment.Repos) == 0 || entry.Spec.Restore {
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
