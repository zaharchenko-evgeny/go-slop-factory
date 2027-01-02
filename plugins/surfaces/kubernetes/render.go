package kubernetes

import (
	"bytes"
	"crypto/sha256"
	"embed"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"maps"
	"slices"
	"text/template"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/kubekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/orchestratorkit"
)

const (
	// StateBase is where the state PVC is mounted in the orchestrator pod. Every factory keeps its
	// state in <StateBase>/<factory>.
	StateBase = "/var/lib/factory"
	// ContainerName is the orchestrator container of the pod.
	ContainerName = "factory"
	// UIContainerName is the read-only progress UI container of the pod, and UIPort its HTTP port.
	UIContainerName = "ui"
	UIPort          = 8765

	labelName        = "app.kubernetes.io/name"
	orchestratorName = "factory-orchestrator"
	annDefinition    = "go-slop-factory/definition-hash"
)

//go:embed templates/*.yaml.tmpl
var templateFS embed.FS

var templates = template.Must(template.New("manifests").Funcs(template.FuncMap{
	// json renders any value as JSON, which is a YAML flow value, so no template output needs quoting.
	"json": func(v any) (string, error) {
		b, err := json.Marshal(v)
		return string(b), err
	},
}).ParseFS(templateFS, "templates/*.yaml.tmpl"))

// Input is everything the manifests depend on.
type Input struct {
	Factory   string // factory name; labels every object
	Surface   string // surface name, as in factory.yaml
	Namespace string
	Image     string

	StorageSize  string
	StorageClass string
	Grace        int // terminationGracePeriodSeconds
	EnvFrom      []string
	Resources    *kubekit.ContainerResources

	// Replicas is 0 or 1: the orchestrator is a single writer.
	Replicas int
	// PollSeconds is the loop's poll interval; the liveness probe allows three of them.
	PollSeconds int

	WebhookService bool
	WebhookPort    int
	IngressHost    string

	// Files is the definition: slash-separated path relative to the definition dir, to content.
	Files map[string][]byte
	// Images is the environment-to-image map the pod executor reads from the definition ConfigMap.
	Images map[string]string
}

// Object is one rendered manifest.
type Object struct {
	Kind string
	Name string
	YAML []byte
}

// ResourceName is the name of the StatefulSet, ServiceAccount, Role, RoleBinding, Service and Ingress.
func ResourceName(factory string) string { return "factory-" + factory }

// PodName is the only pod of the orchestrator StatefulSet.
func PodName(factory string) string { return ResourceName(factory) + "-0" }

// Labels are on every object the surface creates, and select what Remove deletes.
func Labels(factory string) map[string]string {
	return map[string]string{kubekit.LabelPartOf: factory, kubekit.LabelManagedBy: kubekit.ManagedBy}
}

func selectorLabels(factory string) map[string]string {
	return map[string]string{kubekit.LabelPartOf: factory, labelName: orchestratorName}
}

// podLabels are the labels of the orchestrator pod: the common ones plus those the StatefulSet selects on.
func podLabels(factory string) map[string]string {
	l := Labels(factory)
	l[labelName] = orchestratorName
	return l
}

// Selector is the label query that finds everything this surface made for factory.
func Selector(factory string) string {
	return kubekit.LabelPartOf + "=" + factory + "," + kubekit.LabelManagedBy + "=" + kubekit.ManagedBy
}

// DefinitionDigest is a stable digest of the definition files. A changed definition changes the pod
// template annotation, which rolls the pod. Its version file does not count: it names the commit, and
// the same files under another commit are the same definition.
func DefinitionDigest(files map[string][]byte) string {
	h := sha256.New()
	for _, p := range slices.Sorted(maps.Keys(files)) {
		if p == core.VersionFile {
			continue
		}
		fmt.Fprintf(h, "%d:%s\n%d:", len(p), p, len(files[p]))
		h.Write(files[p])
		h.Write([]byte{'\n'})
	}
	return hex.EncodeToString(h.Sum(nil))
}

// validFactoryName reports whether the factory name makes valid resource names and label values.
func validFactoryName(name string) error {
	if !dnsLabel.MatchString(name) || len(kubekit.DefinitionName(name)) > kubekit.MaxNameLen {
		return fmt.Errorf("factory name %q must be a lowercase DNS label of at most %d characters to name Kubernetes objects", name, kubekit.MaxNameLen-len("factory--definition"))
	}
	return nil
}

// Render returns the manifests of one factory, in apply order. It is a pure function of in.
func Render(in Input) ([]Object, error) {
	if err := validFactoryName(in.Factory); err != nil {
		return nil, err
	}
	if in.Replicas != 0 && in.Replicas != 1 {
		return nil, fmt.Errorf("replicas %d: the orchestrator is a single writer, 0 or 1 only", in.Replicas)
	}
	if in.Namespace == "" || in.Image == "" || in.StorageSize == "" || in.Surface == "" {
		return nil, errors.New("render needs namespace, image, storage size and surface")
	}
	data, binary, items, err := kubekit.ConfigMapItems(in.Files)
	if err != nil {
		return nil, err
	}
	if items, err = kubekit.AddImages(data, items, in.Images); err != nil {
		return nil, err
	}
	view, err := viewOf(in, data, binary, items)
	if err != nil {
		return nil, err
	}
	name := ResourceName(in.Factory)

	kinds := []struct{ file, kind, name string }{
		{"serviceaccount", "ServiceAccount", name},
		{"role", "Role", name},
		{"rolebinding", "RoleBinding", name},
		{"configmap", "ConfigMap", kubekit.DefinitionName(in.Factory)},
		{"statefulset", "StatefulSet", name},
	}
	if in.WebhookService {
		kinds = append(kinds, struct{ file, kind, name string }{"service", "Service", name})
		if in.IngressHost != "" {
			kinds = append(kinds, struct{ file, kind, name string }{"ingress", "Ingress", name})
		}
	}
	out := make([]Object, 0, len(kinds))
	for _, k := range kinds {
		var b bytes.Buffer
		if err := templates.ExecuteTemplate(&b, k.file+".yaml.tmpl", view); err != nil {
			return nil, fmt.Errorf("render %s: %w", k.kind, err)
		}
		out = append(out, Object{Kind: k.kind, Name: k.name, YAML: b.Bytes()})
	}
	return out, nil
}

// viewOf is the data every template renders from.
func viewOf(in Input, data, binary map[string]string, items []map[string]string) (map[string]any, error) {
	name := ResourceName(in.Factory)
	stateRoot := StateBase + "/" + in.Factory
	poll := in.PollSeconds
	if poll <= 0 {
		poll = 30
	}
	maxAge := max(3*poll, 120)
	view := map[string]any{
		"Name":           name,
		"DefinitionName": kubekit.DefinitionName(in.Factory),
		"Namespace":      in.Namespace,
		"Labels":         Labels(in.Factory),
		"SelectorLabels": selectorLabels(in.Factory),
		"PodLabels":      podLabels(in.Factory),
		"Image":          in.Image,
		"Replicas":       in.Replicas,
		"GraceSeconds":   in.Grace,
		"StorageSize":    in.StorageSize,
		"StorageClass":   in.StorageClass,
		"StateBase":      StateBase,
		"DefinitionDir":  kubekit.DefinitionDir,
		"Data":           data,
		"BinaryData":     binary,
		"Items":          items,
		"PodAnnotations": map[string]string{annDefinition: DefinitionDigest(in.Files)},
		"Command":        []string{"factory", "-C", kubekit.DefinitionDir, "--surface", in.Surface, "start", "--foreground"},
		"Env": []map[string]any{
			{"name": "FACTORY_STATE", "value": StateBase},
			{"name": "FACTORY_IMAGE", "value": in.Image},
			{"name": "POD_NAME", "valueFrom": map[string]any{"fieldRef": map[string]string{"fieldPath": "metadata.name"}}},
			{"name": "POD_NAMESPACE", "valueFrom": map[string]any{"fieldRef": map[string]string{"fieldPath": "metadata.namespace"}}},
		},
		"UIPort": UIPort,
		// The UI is best effort: a failure restarts it in place and never takes the pod's readiness with it.
		// The shell is process 1, which ignores SIGTERM unless it traps it, and would hold the pod for its whole grace period.
		"UICommand": []string{"sh", "-c", fmt.Sprintf(`trap 'exit 0' TERM; while :; do factory -C %s --surface %s ui --addr 0.0.0.0:%d & wait $!; sleep 5 & wait $!; done`, kubekit.DefinitionDir, in.Surface, UIPort)},
		"LivenessCommand": []string{"sh", "-c", fmt.Sprintf(
			`f=%s/%s; [ -f "$f" ] && [ $(( $(date +%%s) - $(stat -c %%Y "$f") )) -lt %d ]`, stateRoot, orchestratorkit.HeartbeatFile, maxAge)},
		"WebhookPort": in.WebhookPort,
		"IngressHost": in.IngressHost,
	}
	var envFrom []map[string]any
	for _, s := range in.EnvFrom {
		envFrom = append(envFrom, map[string]any{"secretRef": map[string]string{"name": s}})
	}
	view["EnvFrom"] = envFrom
	if !in.Resources.IsEmpty() {
		view["Resources"] = in.Resources.ToMap()
	}
	if in.WebhookService {
		if in.WebhookPort < 1 || in.WebhookPort > 65535 {
			return nil, fmt.Errorf("webhook port %d out of range", in.WebhookPort)
		}
		view["Ports"] = []map[string]any{{"name": "webhook", "containerPort": in.WebhookPort}}
	}
	return view, nil
}

// Join concatenates rendered objects into one multi-document stream.
func Join(objs []Object) []byte {
	var b bytes.Buffer
	for i, o := range objs {
		if i > 0 {
			b.WriteString("---\n")
		}
		b.Write(o.YAML)
		if !bytes.HasSuffix(o.YAML, []byte("\n")) {
			b.WriteByte('\n')
		}
	}
	return b.Bytes()
}
