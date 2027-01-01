// Package pod runs the agent in a Kubernetes pod, the way the docker executor runs it in a
// container with checkout: container. Repositories are cloned into an emptyDir at /workspace,
// the run's config and skills dirs are copied in with tar over `kubectl exec`, and the agent
// runs detached inside the pod so a dropped exec stream never kills it.
package pod

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"log/slog"
	"os"
	"strings"
	"sync"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/kubekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// Type is the executor type name in factory.yaml.
const Type = "pod"

// Executor implements runtimekit.Executor with Kubernetes pods driven through kubectl.
type Executor struct {
	*common.Containers
	name       string
	cfg        kubekit.PodConfig
	tmpl       *Template
	run        kubekit.Runner
	book       common.Book
	getenv     func(string) string
	now        func() time.Time
	logf       func(format string, args ...any)
	retryDelay time.Duration
	baseDir    string
	policyWait time.Duration // wait after applying a NetworkPolicy: CNIs enforce it asynchronously

	// definitionDir is where the orchestrator mounts the definition ConfigMap; tests replace it.
	definitionDir string
	noDefinition  sync.Once // logs once that pods run without the definition

	mu      sync.Mutex
	runs    map[core.RunID]*runState
	envTmpl map[string]*Template // environments.<env>.pod.template by path
}

var (
	_ runtimekit.Executor          = (*Executor)(nil)
	_ runtimekit.ContainerExecutor = (*Executor)(nil)
)

// NewWithRunner builds a pod executor with a custom kubectl runner. template is the pod_template
// document; empty means a bare pod from cfg.Image.
func NewWithRunner(name string, cfg kubekit.PodConfig, template []byte, run kubekit.Runner) (*Executor, error) {
	if err := normalize(&cfg); err != nil {
		return nil, fmt.Errorf("executor %q: %w", name, err)
	}
	tmpl, err := ParseTemplate(template, cfg)
	if err != nil {
		return nil, fmt.Errorf("executor %q: %w", name, err)
	}
	e := &Executor{
		name: name, cfg: cfg, tmpl: tmpl, run: run, getenv: os.Getenv, now: time.Now, retryDelay: 2 * time.Second, policyWait: policySettle,
		logf:          func(format string, args ...any) { slog.Info(fmt.Sprintf(format, args...)) },
		definitionDir: kubekit.DefinitionDir,
		runs:          map[core.RunID]*runState{},
	}
	e.Containers = e.newContainers()
	return e, nil
}

func (e *Executor) Name() string { return e.name }

func (e *Executor) Caps() runtimekit.Caps {
	iso := e.cfg.Isolation
	if iso == "" {
		iso = "container"
	}
	return runtimekit.Caps{Isolation: iso, NetworkPolicy: e.cfg.NetworkEnforced, RestoreWorkspace: e.cfg.Reuse, Relay: true}
}

// Prepare computes the in-pod workspace and refuses a network policy or pod template this
// executor cannot honour.
func (e *Executor) Prepare(_ context.Context, spec runtimekit.WorkspaceSpec) (runtimekit.Workspace, error) {
	if err := checkNetwork(e.cfg, common.NetworkMode(spec, e.cfg.Config)); err != nil {
		return runtimekit.Workspace{}, fmt.Errorf("executor %q: %w", e.name, err)
	}
	if _, err := e.templateFor(spec); err != nil {
		return runtimekit.Workspace{}, fmt.Errorf("executor %q: %w", e.name, err)
	}
	if _, err := e.resourcesFor(spec); err != nil {
		return runtimekit.Workspace{}, fmt.Errorf("executor %q: %w", e.name, err)
	}
	ws, err := common.ContainerWorkspace(spec)
	if err != nil {
		return ws, err
	}
	e.book.Record(spec, ws)
	return ws, nil
}

// kc prefixes args with the configured kubeconfig context and namespace.
func (e *Executor) kc(args ...string) []string {
	var pre []string
	if e.cfg.Context != "" {
		pre = append(pre, "--context", e.cfg.Context)
	}
	if e.cfg.Namespace != "" {
		pre = append(pre, "-n", e.cfg.Namespace)
	}
	return append(pre, args...)
}

func (e *Executor) kubectl(ctx context.Context, args ...string) (kubekit.Result, error) {
	return e.run(ctx, kubekit.Call{Args: e.kc(args...)})
}

// execCall builds `kubectl exec [-i] -c <container> <pod> -- argv...`.
func (e *Executor) execCall(pod string, stdin io.Reader, stdout io.Writer, argv ...string) kubekit.Call {
	args := []string{"exec"}
	if stdin != nil {
		args = append(args, "-i")
	}
	args = append(args, "-c", e.cfg.Container, pod, "--")
	return kubekit.Call{Args: e.kc(append(args, argv...)...), Stdin: stdin, Stdout: stdout}
}

// shell runs a script in the pod.
func (e *Executor) shell(ctx context.Context, pod, script string) (kubekit.Result, error) {
	return e.run(ctx, e.execCall(pod, nil, nil, "sh", "-c", script))
}

func (e *Executor) taskPod(taskKey string) string { return taskPodName(e.name, taskKey) }

func (e *Executor) podManifest(name string, entry common.Entry, id core.RunID) ([]byte, error) {
	labels := factoryLabels(entry.Spec.FactoryName)
	labels[labelName] = labelValue(e.name)
	ann := map[string]string{}
	if e.cfg.ReusesSpec(entry.Spec) {
		labels[labelTask] = labelValue(entry.Spec.TaskKey)
		ann[labelTask] = entry.Spec.TaskKey
	}
	labels[labelRun] = labelValue(string(id))
	ann[labelRun] = string(id)
	if entry.Spec.Resolved != nil && entry.Spec.Resolved.Revision != "" {
		ann[annTeamRevision] = entry.Spec.Resolved.Revision
	}
	tmpl, err := e.templateFor(entry.Spec)
	if err != nil {
		return nil, err
	}
	res, err := e.resourcesFor(entry.Spec)
	if err != nil {
		return nil, err
	}
	in := PodInput{Name: name, StateDir: entry.Spec.StateDir, Labels: labels, Annotations: ann, Resources: res}
	if in.ToolImage, err = e.toolImage(entry.Spec); err != nil {
		return nil, err
	}
	// The ConfigMap exists only in the orchestrator's namespace, so a pod elsewhere would never start.
	if e.mountsDefinition() {
		files, err := kubekit.CollectFiles(e.definitionDir)
		if err != nil {
			return nil, fmt.Errorf("read definition for agent pods: %w", err)
		}
		if _, _, in.DefinitionItems, err = kubekit.ConfigMapItems(files); err != nil {
			return nil, fmt.Errorf("definition for agent pods: %w", err)
		}
		in.DefinitionName = kubekit.DefinitionName(entry.Spec.FactoryName)
		_, in.TeamSetup = files[runtimekit.TeamSetupScript]
	} else {
		e.noDefinition.Do(func() {
			log.Printf("pod executor %s: FACTORY_DIR %s is unavailable in pods, which see it only in the orchestrator pod's namespace", e.name, e.definitionDir)
		})
	}
	return tmpl.Render(in)
}

// ensurePod makes sure a Running-or-starting pod called name exists and reports whether it
// created one. Only a reused task pod can already exist; a dead one is replaced.
func (e *Executor) ensurePod(ctx context.Context, name string, entry common.Entry, id core.RunID) (bool, error) {
	if e.cfg.ReusesSpec(entry.Spec) {
		res, err := e.kubectl(ctx, "get", "pod", name, "-o", "jsonpath={.status.phase}")
		switch {
		case err == nil && (res.Stdout == "Running" || res.Stdout == "Pending"):
			_, _ = e.kubectl(ctx, "annotate", "pod", name, annIdleSince+"-")
			return false, nil
		case err == nil:
			if derr := e.deletePod(ctx, name); derr != nil {
				return false, derr
			}
		case !kubekit.IsNotFound(err):
			return false, err
		}
	}
	manifest, err := e.podManifest(name, entry, id)
	if err != nil {
		return false, err
	}
	_, err = e.run(ctx, kubekit.Call{Args: e.kc("create", "-f", "-"), Stdin: bytes.NewReader(manifest)})
	if isAlreadyExists(err) {
		if derr := e.deletePod(ctx, name); derr != nil {
			return false, derr
		}
		_, err = e.run(ctx, kubekit.Call{Args: e.kc("create", "-f", "-"), Stdin: bytes.NewReader(manifest)})
	}
	return err == nil, err
}

// deletePod removes a pod and waits until it is gone; a missing pod is fine.
func (e *Executor) deletePod(ctx context.Context, name string) error {
	_, err := e.kubectl(ctx, "delete", "pod", name, "--ignore-not-found", "--wait=true", "--grace-period=1")
	if err != nil && !kubekit.IsNotFound(err) {
		return fmt.Errorf("delete pod %s: %w", name, err)
	}
	return e.deletePolicy(ctx, name)
}

func (e *Executor) getRun(id core.RunID) *runState {
	e.mu.Lock()
	defer e.mu.Unlock()
	return e.runs[id]
}

// Stop kills the agent in the pod and wakes Collect. The pod stays until Teardown.
func (e *Executor) Stop(ctx context.Context, id core.RunID) error {
	r := e.getRun(id)
	if r == nil {
		return nil
	}
	e.mu.Lock()
	r.stopped = true
	e.mu.Unlock()
	defer r.cancel()
	if _, err := e.shell(ctx, r.pod, stopScript(r.ws)); err != nil && !kubekit.IsNotFound(err) {
		return fmt.Errorf("stop run %s: %w", id, err)
	}
	return nil
}

// Teardown deletes a single-run pod. A reused task pod stays until ReleaseTask or PruneIdle.
func (e *Executor) Teardown(ctx context.Context, id core.RunID) error {
	reused := e.Reused(id)
	target := e.Target(id)
	e.mu.Lock()
	r := e.runs[id]
	delete(e.runs, id)
	e.mu.Unlock()
	e.End(id)
	if r != nil {
		r.cancel()
	}
	e.book.Forget(id)
	if reused {
		return e.markIdle(ctx, target)
	}
	return e.deletePod(ctx, target)
}

// List returns the run ids of this executor's pods.
func (e *Executor) List(ctx context.Context) ([]core.RunID, error) {
	res, err := e.kubectl(ctx, "get", "pods", "-l", labelName+"="+labelValue(e.name), "-o",
		`jsonpath={range .items[*]}{.metadata.annotations.factory\.run}{"\n"}{end}`)
	if err != nil {
		return nil, err
	}
	var ids []core.RunID
	for _, line := range strings.Split(res.Stdout, "\n") {
		if line = strings.TrimSpace(line); line != "" {
			ids = append(ids, core.RunID(line))
		}
	}
	return ids, nil
}
