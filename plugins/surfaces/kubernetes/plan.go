package kubernetes

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/kubekit"
)

func (s *Surface) Plan(ctx context.Context, def core.Definition) (core.Plan, error) {
	if _, err := s.Validate(def); err != nil {
		return core.Plan{}, err
	}
	if err := s.refuseInPod(def, "plan"); err != nil {
		return core.Plan{}, err
	}
	imgs, err := s.toolImages(ctx, def)
	if err != nil {
		return core.Plan{}, err
	}
	objs, files, cur, err := s.manifests(ctx, def, imageMap(imgs))
	if err != nil {
		return core.Plan{}, err
	}
	plan := core.Plan{Surface: s.name}
	add := func(action, kind, name, detail string) {
		plan.Items = append(plan.Items, core.PlanItem{Action: action, Kind: kind, Name: name, Detail: detail})
	}
	nsExists, err := s.namespaceExists(ctx)
	if err != nil {
		return core.Plan{}, err
	}
	if nsExists {
		add("noop", "Namespace", s.cfg.Namespace, "")
	} else {
		add("create", "Namespace", s.cfg.Namespace, "")
	}
	changed := map[string]bool{}
	if nsExists {
		if changed, err = s.diffObjects(ctx, objs); err != nil {
			return core.Plan{}, err
		}
	}
	existing := map[string]bool{}
	if nsExists {
		if existing, err = s.existing(ctx, def); err != nil {
			return core.Plan{}, err
		}
	}
	for _, o := range objs {
		key := o.Kind + "/" + o.Name
		action := "create"
		switch {
		case existing[key] && changed[key]:
			action = "update"
		case existing[key]:
			action = "noop"
		}
		detail := ""
		switch o.Kind {
		case "ConfigMap":
			detail = fmt.Sprintf("%d definition file(s), hash %s", len(files), DefinitionDigest(files)[:12])
		case "StatefulSet":
			img, err := s.orchestratorImage(def)
			if err != nil {
				return core.Plan{}, err
			}
			detail = fmt.Sprintf("replicas %d, image %s", cur.replicas, img)
		}
		add(action, o.Kind, o.Name, detail)
	}
	for _, img := range imgs {
		action := "create"
		if img.deployed {
			action = "noop"
		}
		add(action, "Image", img.ref, "tool image of environment "+img.env+", built and pushed by deploy")
	}
	dirs, err := s.planManifests(ctx, def, nsExists)
	if err != nil {
		return core.Plan{}, err
	}
	plan.Items = append(plan.Items, dirs...)
	if w := s.fileTrackerWarning(def); w != "" {
		add("noop", "Warning", "file tracker", w)
	}
	return plan, nil
}

// planManifests diffs each manifests dir against the cluster.
func (s *Surface) planManifests(ctx context.Context, def core.Definition, nsExists bool) ([]core.PlanItem, error) {
	var items []core.PlanItem
	for _, dir := range s.cfg.Manifests {
		built, err := s.buildManifests(ctx, def, dir)
		if err != nil {
			return nil, err
		}
		action := "create"
		if nsExists {
			if d, err := s.diffStream(ctx, built); err != nil {
				return nil, err
			} else if d {
				action = "update"
			} else {
				action = "noop"
			}
		}
		items = append(items, core.PlanItem{Action: action, Kind: "Manifests", Name: dir, Detail: "kustomize"})
	}
	return items, nil
}

func (s *Surface) fileTrackerWarning(def core.Definition) string {
	var names []string
	for n, t := range def.Factory.Trackers {
		if t.Adapter == "sqlite" || t.Adapter == "markdown" {
			names = append(names, n)
		}
	}
	if len(names) == 0 {
		return ""
	}
	return fmt.Sprintf("tracker(s) %s live on the orchestrator PVC; agents in pods cannot read them, so `factory ask --wait` fails there (use `factory outcome <name> --questions`)", strings.Join(names, ", "))
}

func (s *Surface) namespaceExists(ctx context.Context) (bool, error) {
	_, err := s.kube(ctx, kubekit.Call{Args: s.ctxFlags("get", "namespace", s.cfg.Namespace, "-o", "name")})
	if kubekit.IsNotFound(err) {
		return false, nil
	}
	return err == nil, err
}

func (s *Surface) ctxFlags(args ...string) []string {
	if s.cfg.Context == "" {
		return args
	}
	return append([]string{"--context", s.cfg.Context}, args...)
}

func (s *Surface) existing(ctx context.Context, def core.Definition) (map[string]bool, error) {
	res, err := s.kubectl(ctx, nil, "get", "serviceaccount,role,rolebinding,configmap,statefulset,service,ingress",
		"-l", Selector(def.Factory.Name), "-o", `jsonpath={range .items[*]}{.kind}/{.metadata.name}{"\n"}{end}`)
	if err != nil {
		return nil, err
	}
	out := map[string]bool{}
	for _, l := range strings.Split(res.Stdout, "\n") {
		if l = strings.TrimSpace(l); l != "" {
			out[l] = true
		}
	}
	return out, nil
}

func (s *Surface) diffObjects(ctx context.Context, objs []Object) (map[string]bool, error) {
	changed := map[string]bool{}
	for _, o := range objs {
		d, err := s.diffStream(ctx, o.YAML)
		if err != nil {
			return nil, fmt.Errorf("diff %s/%s: %w", o.Kind, o.Name, err)
		}
		changed[o.Kind+"/"+o.Name] = d
	}
	return changed, nil
}

func (s *Surface) diffStream(ctx context.Context, manifest []byte) (bool, error) {
	res, err := s.kubectl(ctx, manifest, "diff", "--server-side", "--force-conflicts", "--field-manager="+fieldManager, "-f", "-")
	if err != nil && res.Code == 1 {
		return true, nil
	}
	return false, err
}

func (s *Surface) buildManifests(ctx context.Context, def core.Definition, dir string) ([]byte, error) {
	abs := filepath.Join(def.Dir, dir)
	if fi, err := os.Stat(abs); err != nil || !fi.IsDir() {
		return nil, fmt.Errorf("manifests %q: not a directory in %s", dir, def.Dir)
	}
	built, err := s.kube(ctx, kubekit.Call{Args: s.ctxFlags("kustomize", abs)})
	if err != nil {
		return nil, fmt.Errorf("manifests %q: %w", dir, err)
	}
	lbl := s.ctxFlags("label", "--local", "-f", "-", "--overwrite", "-o", "yaml",
		kubekit.LabelPartOf+"="+def.Factory.Name, kubekit.LabelManagedBy+"="+kubekit.ManagedBy)
	labeled, err := s.kube(ctx, kubekit.Call{Args: lbl, Stdin: strings.NewReader(built.Stdout)})
	if err != nil {
		return nil, fmt.Errorf("manifests %q: label objects: %w", dir, err)
	}
	return []byte(labeled.Stdout), nil
}
