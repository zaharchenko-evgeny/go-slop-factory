package pod

import (
	"encoding/json"
	"errors"
	"fmt"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/kubekit"
)

const (
	workspaceVolume  = "workspace"
	definitionVolume = "definition"
	factoryBinName   = "factory-bin"
	toolsVolume      = "factory-tools"
	stateVolume      = "factory-state"
	factoryBinDir    = "/opt/factory/bin"
	labelPrefix      = "factory."

	labelName       = "factory.name"
	labelRun        = "factory.run"
	labelTask       = "factory.task"
	annTeamRevision = "factory.team-revision"
)

// factoryLabels labels an object as part of factory, so that undeploying it removes the object.
func factoryLabels(factory string) map[string]string {
	if factory == "" {
		return map[string]string{}
	}
	return map[string]string{kubekit.LabelPartOf: labelValue(factory), kubekit.LabelManagedBy: kubekit.ManagedBy}
}

type obj = map[string]any

// Template is a validated pod skeleton. Render fills in what the executor owns.
type Template struct {
	pod          obj
	container    string
	image        string
	factoryImage string
}

// PodInput is what the executor owns in a rendered pod.
type PodInput struct {
	Name string
	// StateDir is the orchestrator's state directory; the run's config and skills dirs live
	// under it and are created in the pod at the same paths, so an emptyDir is mounted there.
	StateDir    string
	Labels      map[string]string
	Annotations map[string]string
	// DefinitionName mounts that ConfigMap read-only at kubekit.DefinitionDir; empty mounts none.
	DefinitionName string
	// DefinitionItems map each ConfigMap key back to its relative path.
	DefinitionItems []map[string]string
	// TeamSetup reports that the mounted definition carries setup.sh, which prepares the pinned
	// factory binary inside the agent container, so the factory-bin init container is omitted.
	TeamSetup bool
	// ToolImage replaces the agent image with one that carries the tools at common.ContainerToolsRoot,
	// which then gets no emptyDir that would hide them.
	ToolImage string
	// Resources overlays requests/limits onto the agent container when non-empty.
	Resources *kubekit.ContainerResources
}

func asObj(v any) obj {
	m, _ := v.(obj)
	return m
}

func asList(v any) []any {
	l, _ := v.([]any)
	return l
}

// ParseTemplate validates a v1 Pod or PodTemplate document, or builds a bare pod when raw is empty.
// It refuses every field the executor owns.
func ParseTemplate(raw []byte, c kubekit.PodConfig) (*Template, error) {
	t := &Template{container: c.Container, image: c.Image, factoryImage: c.FactoryImage}
	if len(strings.TrimSpace(string(raw))) == 0 {
		if c.Image == "" {
			return nil, errors.New("pod needs image or pod_template")
		}
		t.pod = obj{"metadata": obj{}, "spec": obj{"containers": []any{obj{"name": c.Container}}}}
		return t, t.validate(c)
	}
	var doc obj
	if err := yaml.Unmarshal(raw, &doc); err != nil {
		return nil, fmt.Errorf("parse pod_template: %w", err)
	}
	switch kind, _ := doc["kind"].(string); kind {
	case "Pod":
		t.pod = doc
	case "PodTemplate":
		t.pod = asObj(doc["template"])
		if t.pod == nil {
			return nil, errors.New("pod_template: PodTemplate has no template")
		}
	default:
		return nil, fmt.Errorf("pod_template: kind %q is not Pod or PodTemplate", kind)
	}
	if t.pod["metadata"] == nil {
		t.pod["metadata"] = obj{}
	}
	if asObj(t.pod["spec"]) == nil {
		return nil, errors.New("pod_template: no spec")
	}
	return t, t.validate(c)
}

func (t *Template) agent() obj {
	for _, c := range asList(asObj(t.pod["spec"])["containers"]) {
		if m := asObj(c); m != nil && m["name"] == t.container {
			return m
		}
	}
	return nil
}

func (t *Template) validate(c kubekit.PodConfig) error {
	meta, spec := asObj(t.pod["metadata"]), asObj(t.pod["spec"])
	if meta["name"] != nil || meta["generateName"] != nil {
		return errors.New("pod_template: metadata.name is owned by the executor")
	}
	if ns, _ := meta["namespace"].(string); ns != "" && ns != c.Namespace {
		return fmt.Errorf("pod_template: metadata.namespace %q differs from namespace %q", ns, c.Namespace)
	}
	for _, field := range []string{"labels", "annotations"} {
		for k := range asObj(meta[field]) {
			if strings.HasPrefix(k, labelPrefix) || (field == "labels" && (k == kubekit.LabelPartOf || k == kubekit.LabelManagedBy)) {
				return fmt.Errorf("pod_template: %s key %q is reserved for the executor", field, k)
			}
		}
	}
	a := t.agent()
	if a == nil {
		return fmt.Errorf("pod_template: no container named %q", t.container)
	}
	if a["command"] != nil || a["args"] != nil {
		return fmt.Errorf("pod_template: container %q command and args are owned by the executor", t.container)
	}
	if im, _ := a["image"].(string); im == "" && t.image == "" {
		return fmt.Errorf("pod_template: container %q has no image and the executor sets none", t.container)
	}
	for _, m := range asList(a["volumeMounts"]) {
		mm := asObj(m)
		if mm["mountPath"] == common.ContainerWorkspaceRoot || mm["name"] == workspaceVolume {
			return fmt.Errorf("pod_template: the %s volume and mount are owned by the executor", common.ContainerWorkspaceRoot)
		}
		if mm["mountPath"] == kubekit.DefinitionDir || mm["name"] == definitionVolume {
			return fmt.Errorf("pod_template: the definition volume and %s mount are owned by the executor", kubekit.DefinitionDir)
		}
		if mm["mountPath"] == common.ContainerToolsRoot || mm["name"] == toolsVolume {
			return fmt.Errorf("pod_template: the tools volume and %s mount are owned by the executor", common.ContainerToolsRoot)
		}
	}
	for _, v := range asList(spec["volumes"]) {
		if n, _ := asObj(v)["name"].(string); n == workspaceVolume || n == stateVolume || n == definitionVolume || n == toolsVolume || (t.factoryImage != "" && n == factoryBinName) {
			return fmt.Errorf("pod_template: volume %q is owned by the executor", n)
		}
	}
	for _, ic := range asList(spec["initContainers"]) {
		if n, _ := asObj(ic)["name"].(string); t.factoryImage != "" && n == factoryBinName {
			return fmt.Errorf("pod_template: init container %q is owned by the executor", n)
		}
	}
	if c.Isolation == "microvm" {
		if rc, _ := spec["runtimeClassName"].(string); rc == "" {
			return errors.New("isolation microvm needs spec.runtimeClassName in the pod_template")
		}
	}
	return nil
}

func deepCopy(o obj) (obj, error) {
	b, err := json.Marshal(o)
	if err != nil {
		return nil, err
	}
	var out obj
	return out, json.Unmarshal(b, &out)
}

func mergeStrings(dst obj, src map[string]string) obj {
	if dst == nil {
		dst = obj{}
	}
	for k, v := range src {
		dst[k] = v
	}
	return dst
}

// Render returns the pod manifest as JSON. It is a pure function of the template and in.
func (t *Template) Render(in PodInput) ([]byte, error) {
	pod, err := deepCopy(t.pod)
	if err != nil {
		return nil, fmt.Errorf("render pod: %w", err)
	}
	pod["apiVersion"], pod["kind"] = "v1", "Pod"
	meta, spec := asObj(pod["metadata"]), asObj(pod["spec"])
	meta["name"] = in.Name
	meta["labels"] = mergeStrings(asObj(meta["labels"]), in.Labels)
	meta["annotations"] = mergeStrings(asObj(meta["annotations"]), in.Annotations)
	if spec["restartPolicy"] == nil {
		spec["restartPolicy"] = "Never"
	}
	if _, set := spec["automountServiceAccountToken"]; !set {
		spec["automountServiceAccountToken"] = false
	}
	spec["volumes"] = append(asList(spec["volumes"]), obj{"name": workspaceVolume, "emptyDir": obj{}})

	var agent obj
	for _, c := range asList(spec["containers"]) {
		if m := asObj(c); m["name"] == t.container {
			agent = m
		}
	}
	agent["command"] = []any{"sh", "-c", keepAlive}
	delete(agent, "args")
	if t.image != "" {
		agent["image"] = t.image
	}
	if !in.Resources.IsEmpty() {
		agent["resources"] = in.Resources.Overlay(asObj(agent["resources"]))
	}
	mounts := append(asList(agent["volumeMounts"]), obj{"name": workspaceVolume, "mountPath": common.ContainerWorkspaceRoot})
	if in.ToolImage != "" {
		agent["image"] = in.ToolImage
	} else {
		// a writable tools root, so a non-root agent image can have its tools installed
		spec["volumes"] = append(asList(spec["volumes"]), obj{"name": toolsVolume, "emptyDir": obj{}})
		mounts = append(mounts, obj{"name": toolsVolume, "mountPath": common.ContainerToolsRoot})
	}
	if t.factoryImage != "" && !in.TeamSetup {
		spec["volumes"] = append(asList(spec["volumes"]), obj{"name": factoryBinName, "emptyDir": obj{}})
		mounts = append(mounts, obj{"name": factoryBinName, "mountPath": factoryBinDir, "readOnly": true})
		spec["initContainers"] = append(asList(spec["initContainers"]), obj{
			"name": factoryBinName, "image": t.factoryImage,
			"command":      []any{"cp", "/usr/local/bin/factory", factoryBinDir + "/factory"},
			"volumeMounts": []any{obj{"name": factoryBinName, "mountPath": factoryBinDir}},
		})
	}
	if in.StateDir != "" {
		spec["volumes"] = append(asList(spec["volumes"]), obj{"name": stateVolume, "emptyDir": obj{}})
		mounts = append(mounts, obj{"name": stateVolume, "mountPath": in.StateDir})
	}
	if in.DefinitionName != "" {
		cm := obj{"name": in.DefinitionName}
		if len(in.DefinitionItems) > 0 {
			cm["items"] = in.DefinitionItems
		}
		spec["volumes"] = append(asList(spec["volumes"]), obj{"name": definitionVolume, "configMap": cm})
		mounts = append(mounts, obj{"name": definitionVolume, "mountPath": kubekit.DefinitionDir, "readOnly": true})
	}
	agent["volumeMounts"] = mounts
	return json.Marshal(pod)
}

// keepAlive holds the pod open until the executor deletes it; PID 1 exits on TERM.
const keepAlive = "trap 'exit 0' TERM INT; while :; do sleep 3600 & wait $!; done"
