package kubernetes

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/kubekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

const (
	fieldManager   = "go-slop-factory"
	rolloutTimeout = 5 * time.Minute
)

// scope is the kubectl flags that pick the cluster and namespace.
func (s *Surface) scope() []string {
	var f []string
	if s.cfg.Context != "" {
		f = append(f, "--context", s.cfg.Context)
	}
	return append(f, "-n", s.cfg.Namespace)
}

func (s *Surface) kubectl(ctx context.Context, stdin []byte, args ...string) (kubekit.Result, error) {
	c := kubekit.Call{Args: append(s.scope(), args...)}
	if stdin != nil {
		c.Stdin = bytes.NewReader(stdin)
	}
	return s.kube(ctx, c)
}

// current is what the cluster holds of the orchestrator StatefulSet.
type current struct {
	exists   bool
	replicas int
}

func (s *Surface) current(ctx context.Context, def core.Definition) (current, error) {
	res, err := s.kubectl(ctx, nil, "get", "statefulset", ResourceName(def.Factory.Name), "-o", "jsonpath={.spec.replicas}")
	if kubekit.IsNotFound(err) {
		return current{}, nil
	}
	if err != nil {
		return current{}, err
	}
	n, err := strconv.Atoi(strings.TrimSpace(res.Stdout))
	if err != nil {
		return current{}, fmt.Errorf("read replicas of %s: unexpected %q", ResourceName(def.Factory.Name), res.Stdout)
	}
	return current{exists: true, replicas: n}, nil
}

// manifests renders the orchestrator objects for def, keeping the replica count the cluster has.
func (s *Surface) manifests(ctx context.Context, def core.Definition, images map[string]string) ([]Object, map[string][]byte, current, error) {
	cur, err := s.current(ctx, def)
	if err != nil {
		return nil, nil, cur, fmt.Errorf("read current state of %s: %w", ResourceName(def.Factory.Name), err)
	}
	if cur.replicas > 1 {
		return nil, nil, cur, fmt.Errorf("statefulset %s has %d replicas: the orchestrator is a single writer, scale it to 1 or 0", ResourceName(def.Factory.Name), cur.replicas)
	}
	files, err := kubekit.CollectFiles(def.Dir)
	if err != nil {
		return nil, nil, cur, err
	}
	if files[core.VersionFile], err = runtimekit.VersionMark(ctx, def, DefinitionDigest(files)); err != nil {
		return nil, nil, cur, err
	}
	img, err := s.orchestratorImage(def)
	if err != nil {
		return nil, nil, cur, err
	}
	in := Input{
		Factory: def.Factory.Name, Surface: s.name, Namespace: s.cfg.Namespace, Image: img,
		StorageSize: s.cfg.Storage.Size, StorageClass: s.cfg.Storage.Class, Grace: int(s.cfg.grace.Seconds()),
		EnvFrom: s.cfg.EnvFrom, Resources: s.cfg.Resources, Replicas: cur.replicas, PollSeconds: int(s.pollInterval().Seconds()),
		WebhookService: s.cfg.Webhooks.Service, IngressHost: s.cfg.Webhooks.Ingress.Host, Files: files, Images: images,
	}
	if in.WebhookService {
		in.WebhookPort = s.webhookPort()
	}
	objs, err := Render(in)
	return objs, files, cur, err
}

func (s *Surface) pollInterval() time.Duration {
	if d, err := time.ParseDuration(s.rt.PollInterval); err == nil && d > 0 {
		return d
	}
	return 30 * time.Second
}

// Plan validates the definition, renders the manifests and diffs them against the cluster.
// fileTrackerWarning reports trackers that keep their data on the orchestrator PVC, where agent pods cannot read it.
// ctxFlags prefixes args with the context only, for cluster-scoped calls.
// existing lists the objects of the factory that the cluster already has, as Kind/name.
// diffObjects reports which objects differ from the cluster (server-side dry run), as Kind/name.
// diffStream runs `kubectl diff --server-side`: exit code 1 means a difference, more means failure.
// buildManifests runs kustomize on one of the manifests dirs and labels every object with the
// factory's labels, so Remove finds them.
// Apply publishes the tool images, then server-side applies the orchestrator objects keeping the
// current replica count, then the manifests dirs. The namespace is created when it is missing. It
// does not start the factory.
func (s *Surface) Apply(ctx context.Context, def core.Definition, _ core.Plan) error {
	if _, err := s.Validate(def); err != nil {
		return err
	}
	if err := s.refuseInPod(def, "deploy"); err != nil {
		return err
	}
	imgs, err := s.toolImages(ctx, def)
	if err != nil {
		return err
	}
	objs, _, _, err := s.manifests(ctx, def, imageMap(imgs))
	if err != nil {
		return err
	}
	built := make([][]byte, 0, len(s.cfg.Manifests))
	for _, dir := range s.cfg.Manifests {
		b, err := s.buildManifests(ctx, def, dir)
		if err != nil {
			return err
		}
		built = append(built, b)
	}
	if ok, err := s.namespaceExists(ctx); err != nil {
		return err
	} else if !ok {
		if _, err := s.kube(ctx, kubekit.Call{Args: s.ctxFlags("create", "namespace", s.cfg.Namespace)}); err != nil && !strings.Contains(err.Error(), "AlreadyExists") {
			return fmt.Errorf("create namespace %s: %w", s.cfg.Namespace, err)
		}
	}
	// before the ConfigMap names them, so a run never pulls an image that is not pushed
	if err := s.publishImages(ctx, def, imgs); err != nil {
		return err
	}
	if err := s.apply(ctx, Join(objs)); err != nil {
		return fmt.Errorf("apply orchestrator: %w", err)
	}
	for i, b := range built {
		if err := s.apply(ctx, b); err != nil {
			return fmt.Errorf("apply manifests %q: %w", s.cfg.Manifests[i], err)
		}
	}
	return nil
}

func (s *Surface) apply(ctx context.Context, manifest []byte) error {
	_, err := s.kubectl(ctx, manifest, "apply", "--server-side", "--force-conflicts", "--field-manager="+fieldManager, "-f", "-")
	return err
}

// refuseInPod stops a laptop-side lifecycle verb that makes no sense inside the orchestrator pod.
func (s *Surface) refuseInPod(def core.Definition, verb string) error {
	if s.inOwnPod(def) {
		return fmt.Errorf("surface %q: %s changes the cluster and runs from outside the orchestrator pod", s.name, verb)
	}
	return nil
}

// Start scales the StatefulSet to one replica and waits for it to roll out. With opts.Foreground it
// runs the loop in this process, which only the orchestrator pod itself may do: a second driver
// on another machine would break the one-writer rule.
func (s *Surface) Start(ctx context.Context, def core.Definition, opts core.StartOpts) error {
	if opts.Foreground {
		if !s.inOwnPod(def) {
			return fmt.Errorf("surface %q: the loop runs only inside its own pod %s/%s (POD_NAME and POD_NAMESPACE must match), never on this machine; run `factory start` without --foreground to scale the StatefulSet to 1",
				s.name, s.cfg.Namespace, PodName(def.Factory.Name))
		}
		cw, err := s.Validate(def)
		if err != nil {
			return err
		}
		if err := s.ensureStages(ctx, cw); err != nil {
			return err
		}
		return s.Serve(ctx, def, opts)
	}
	if err := s.refuseInPod(def, "start"); err != nil {
		return err
	}
	name := ResourceName(def.Factory.Name)
	cur, err := s.current(ctx, def)
	if err != nil {
		return err
	}
	if !cur.exists {
		return fmt.Errorf("surface %q: %s is not deployed in %s; run `factory deploy` first", s.name, name, s.cfg.Namespace)
	}
	if _, err := s.kubectl(ctx, nil, "scale", "statefulset/"+name, "--replicas=1"); err != nil {
		return err
	}
	if _, err := s.kubectl(ctx, nil, "rollout", "status", "statefulset/"+name, "--timeout="+rolloutTimeout.String()); err != nil {
		return fmt.Errorf("orchestrator did not become ready (kubectl%s logs %s -c %s): %w", s.kubeScope(), PodName(def.Factory.Name), ContainerName, err)
	}
	return nil
}

// Stop scales the StatefulSet to zero: SIGTERM and the grace period let active runs stop. With
// now the pod is force-deleted at once.
func (s *Surface) Stop(ctx context.Context, def core.Definition, now bool) error {
	if err := s.refuseInPod(def, "stop"); err != nil {
		return err
	}
	name := ResourceName(def.Factory.Name)
	cur, err := s.current(ctx, def)
	if err != nil || !cur.exists {
		return err
	}
	if _, err := s.kubectl(ctx, nil, "scale", "statefulset/"+name, "--replicas=0"); err != nil {
		return err
	}
	pod := PodName(def.Factory.Name)
	if now {
		_, err := s.kubectl(ctx, nil, "delete", "pod", pod, "--grace-period=0", "--force", "--ignore-not-found")
		return err
	}
	wait := fmt.Sprintf("--timeout=%ds", int(s.cfg.grace.Seconds())+60)
	_, err = s.kubectl(ctx, nil, "wait", "--for=delete", "pod/"+pod, wait)
	if err != nil && !kubekit.IsNotFound(err) {
		return fmt.Errorf("orchestrator pod %s did not stop: %w", pod, err)
	}
	return nil
}

// Status reports the StatefulSet and, when its pod is ready, the loop's own status read in the pod.
// podStatus reads the loop's status where the journal lives.
// Remove deletes every object of the factory by label, the manifests dirs' too. The state PVC stays,
// with the journal on it, unless purge is set.
func (s *Surface) Remove(ctx context.Context, def core.Definition, purge bool) error {
	if err := s.refuseInPod(def, "undeploy"); err != nil {
		return err
	}
	res, err := s.kube(ctx, kubekit.Call{Args: s.ctxFlags("api-resources", "--verbs=delete", "--namespaced=true", "-o", "name")})
	if err != nil {
		return err
	}
	var kinds []string
	for _, k := range strings.Fields(res.Stdout) {
		switch {
		case k == "events" || strings.HasPrefix(k, "events."), k == "endpoints", strings.HasPrefix(k, "endpointslices"):
			continue // derived objects
		case strings.HasPrefix(k, "persistentvolumeclaims") && !purge:
			continue
		}
		kinds = append(kinds, k)
	}
	if len(kinds) == 0 {
		return errors.New("api-resources listed no namespaced kind")
	}
	// the StatefulSet goes first, so its pod stops before the objects it mounts disappear
	if _, err := s.kubectl(ctx, nil, "delete", "statefulset", "-l", Selector(def.Factory.Name), "--ignore-not-found", "--wait=true"); err != nil {
		return err
	}
	if _, err := s.kubectl(ctx, nil, "delete", strings.Join(kinds, ","), "-l", Selector(def.Factory.Name), "--ignore-not-found", "--wait=true"); err != nil {
		return err
	}
	return nil
}

// webhookPort is the container port of the webhook source.
