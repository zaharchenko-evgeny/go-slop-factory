package kubernetes

import (
	"bytes"
	"fmt"
	"strings"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/kubekit"
)

type obj = map[string]any

func base() Input {
	return Input{
		Factory: "demo", Surface: "cluster", Namespace: "factory", Image: "ghcr.io/o/factory:1",
		StorageSize: "5Gi", Grace: 600, EnvFrom: []string{"tokens"}, Replicas: 1, PollSeconds: 60,
		Files: map[string][]byte{"factory.yaml": []byte("name: demo\n"), "roles/dev.md": []byte("# dev\n")},
	}
}

func parse(t *testing.T, o Object) obj {
	t.Helper()
	var d obj
	if err := yaml.Unmarshal(o.YAML, &d); err != nil {
		t.Fatalf("%s/%s is not YAML: %v\n%s", o.Kind, o.Name, err, o.YAML)
	}
	return d
}

func at(d any, path ...string) any {
	for _, p := range path {
		m, ok := d.(obj)
		if !ok {
			return nil
		}
		d = m[p]
	}
	return d
}

func byKind(t *testing.T, objs []Object) map[string]obj {
	out := map[string]obj{}
	for _, o := range objs {
		out[o.Kind] = parse(t, o)
	}
	return out
}

func TestRenderObjectsLabelsAndStatefulSet(t *testing.T) {
	objs, err := Render(base())
	if err != nil {
		t.Fatal(err)
	}
	var kinds []string
	for _, o := range objs {
		kinds = append(kinds, o.Kind)
	}
	if got := strings.Join(kinds, ","); got != "ServiceAccount,Role,RoleBinding,ConfigMap,StatefulSet" {
		t.Fatalf("kinds = %s", got)
	}
	m := byKind(t, objs)
	for kind, d := range m {
		l, _ := at(d, "metadata", "labels").(obj)
		if l["app.kubernetes.io/part-of"] != "demo" || l["app.kubernetes.io/managed-by"] != "go-slop-factory" {
			t.Errorf("%s labels = %v", kind, l)
		}
		if at(d, "metadata", "namespace") != "factory" {
			t.Errorf("%s namespace = %v", kind, at(d, "metadata", "namespace"))
		}
	}
	sts := m["StatefulSet"]
	if at(sts, "spec", "replicas") != 1 || at(sts, "spec", "serviceName") != "factory-demo" {
		t.Errorf("spec = %v", sts["spec"])
	}
	tmpl := at(sts, "spec", "template").(obj)
	if at(tmpl, "spec", "terminationGracePeriodSeconds") != 600 {
		t.Errorf("grace = %v", at(tmpl, "spec", "terminationGracePeriodSeconds"))
	}
	if len(at(tmpl, "metadata", "annotations").(obj)) != 1 {
		t.Errorf("annotations = %v", at(tmpl, "metadata", "annotations"))
	}
	c := at(tmpl, "spec", "containers").([]any)[0].(obj)
	var cmd []string
	for _, a := range c["command"].([]any) {
		cmd = append(cmd, a.(string))
	}
	if got := strings.Join(cmd, " "); got != "factory -C /etc/factory/definition --surface cluster start --foreground" {
		t.Errorf("command = %s", got)
	}
	env := map[string]any{}
	for _, e := range c["env"].([]any) {
		e := e.(obj)
		if v, ok := e["value"]; ok {
			env[e["name"].(string)] = v
		} else {
			env[e["name"].(string)] = e["valueFrom"]
		}
	}
	if env["FACTORY_STATE"] != "/var/lib/factory" || env["FACTORY_IMAGE"] != "ghcr.io/o/factory:1" {
		t.Errorf("env = %v", env)
	}
	if at(env["POD_NAME"], "fieldRef", "fieldPath") != "metadata.name" || at(env["POD_NAMESPACE"], "fieldRef", "fieldPath") != "metadata.namespace" {
		t.Errorf("downward API = %v %v", env["POD_NAME"], env["POD_NAMESPACE"])
	}
	if at(c["envFrom"].([]any)[0], "secretRef", "name") != "tokens" {
		t.Errorf("envFrom = %v", c["envFrom"])
	}
	probe := strings.Join(func() []string {
		var s []string
		for _, a := range at(c["livenessProbe"], "exec", "command").([]any) {
			s = append(s, a.(string))
		}
		return s
	}(), " ")
	if !strings.Contains(probe, "/var/lib/factory/demo/heartbeat") || !strings.Contains(probe, "-lt 180 ]") {
		t.Errorf("probe = %s", probe)
	}
	var def obj
	for _, v := range at(tmpl, "spec", "volumes").([]any) {
		if v.(obj)["name"] == "definition" {
			def = v.(obj)
		}
	}
	items := at(def, "configMap", "items").([]any)
	if len(items) != 2 || items[1].(obj)["key"] != "roles--dev.md" || items[1].(obj)["path"] != "roles/dev.md" {
		t.Errorf("items = %v", items)
	}
	vct := at(sts, "spec", "volumeClaimTemplates").([]any)[0]
	if at(vct, "spec", "resources", "requests", "storage") != "5Gi" || at(vct, "metadata", "labels", "app.kubernetes.io/part-of") != "demo" {
		t.Errorf("volumeClaimTemplate = %v", vct)
	}
	if at(vct, "spec", "storageClassName") != nil {
		t.Errorf("no class configured, got %v", at(vct, "spec", "storageClassName"))
	}
	role := m["Role"]
	if len(role["rules"].([]any)) != 4 {
		t.Errorf("rules = %v", role["rules"])
	}
	if at(c, "volumeMounts") == nil {
		t.Error("no volume mounts")
	}
	for _, vm := range c["volumeMounts"].([]any) {
		if vm.(obj)["name"] == "definition" && vm.(obj)["readOnly"] != true {
			t.Error("definition mount must be read-only")
		}
	}
}

func TestRenderIsPureAndHashFollowsDefinition(t *testing.T) {
	a, _ := Render(base())
	b, _ := Render(base())
	if !bytes.Equal(Join(a), Join(b)) {
		t.Fatal("render is not repeatable")
	}
	hash := func(in Input) any {
		objs, err := Render(in)
		if err != nil {
			t.Fatal(err)
		}
		return at(byKind(t, objs)["StatefulSet"], "spec", "template", "metadata", "annotations", "go-slop-factory/definition-hash")
	}
	h1 := hash(base())
	in := base()
	in.Files["roles/dev.md"] = []byte("# changed\n")
	if h2 := hash(in); h1 == h2 {
		t.Fatal("a changed definition must change the pod template annotation")
	}
	in = base()
	in.Replicas = 0
	if hash(in) != h1 {
		t.Fatal("replicas must not change the definition hash")
	}
}

func TestRenderReplicasAreZeroOrOne(t *testing.T) {
	for _, n := range []int{-1, 2, 3} {
		in := base()
		in.Replicas = n
		if _, err := Render(in); err == nil || !strings.Contains(err.Error(), "single writer") {
			t.Errorf("replicas %d: err = %v", n, err)
		}
	}
	in := base()
	in.Replicas = 0
	objs, err := Render(in)
	if err != nil || at(byKind(t, objs)["StatefulSet"], "spec", "replicas") != 0 {
		t.Fatalf("replicas 0: %v", err)
	}
}

func TestRenderWebhookServiceAndIngress(t *testing.T) {
	in := base()
	in.WebhookService, in.WebhookPort = true, 9000
	objs, err := Render(in)
	if err != nil {
		t.Fatal(err)
	}
	m := byKind(t, objs)
	if m["Ingress"] != nil || at(m["Service"], "spec", "ports") == nil {
		t.Fatalf("service only: %v", m)
	}
	c := at(m["StatefulSet"], "spec", "template", "spec", "containers").([]any)[0]
	if at(c.(obj)["ports"].([]any)[0], "containerPort") != 9000 {
		t.Errorf("ports = %v", c.(obj)["ports"])
	}
	in.IngressHost = "f.example.com"
	objs, _ = Render(in)
	m = byKind(t, objs)
	rules := at(m["Ingress"], "spec", "rules").([]any)
	if at(rules[0], "host") != "f.example.com" {
		t.Errorf("ingress = %v", m["Ingress"])
	}
	in.WebhookService, in.WebhookPort = false, 0
	objs, _ = Render(in)
	for _, o := range objs {
		if o.Kind == "Service" || o.Kind == "Ingress" {
			t.Errorf("%s rendered without webhooks", o.Kind)
		}
	}
}

func TestRenderDefinitionLimitsAndKeys(t *testing.T) {
	in := base()
	in.Files = map[string][]byte{"big.txt": bytes.Repeat([]byte("x"), kubekit.MaxDefinitionBytes+1)}
	if _, err := Render(in); err == nil || !strings.Contains(err.Error(), "ConfigMap limit") {
		t.Errorf("big definition: %v", err)
	}
	in.Files = map[string][]byte{"a/b": []byte("1"), "a--b": []byte("2")}
	if _, err := Render(in); err == nil || !strings.Contains(err.Error(), "same ConfigMap key") {
		t.Errorf("key collision: %v", err)
	}
	in.Files = map[string][]byte{}
	if _, err := Render(in); err == nil {
		t.Error("empty definition must fail")
	}
	in.Files = map[string][]byte{"bin": {0xff, 0xfe}, "t.txt": []byte("t")}
	objs, err := Render(in)
	if err != nil {
		t.Fatal(err)
	}
	cm := byKind(t, objs)["ConfigMap"]
	if cm["binaryData"] == nil || at(cm, "data", "t.txt") != "t" {
		t.Errorf("configmap = %v", cm)
	}
}

func TestRenderFactoryNames(t *testing.T) {
	for _, bad := range []string{"", "Demo", "a_b", "-x", strings.Repeat("a", 60)} {
		in := base()
		in.Factory = bad
		if _, err := Render(in); err == nil {
			t.Errorf("factory %q must fail", bad)
		}
	}
}

func TestRenderStorageClassAndPollFloor(t *testing.T) {
	in := base()
	in.StorageClass, in.PollSeconds = "fast", 10
	objs, err := Render(in)
	if err != nil {
		t.Fatal(err)
	}
	sts := byKind(t, objs)["StatefulSet"]
	if at(sts, "spec", "volumeClaimTemplates").([]any)[0].(obj)["spec"].(obj)["storageClassName"] != "fast" {
		t.Error("storage class missing")
	}
	if !strings.Contains(string(Join(objs)), "-lt 120 ]") {
		t.Error("the liveness floor is two minutes")
	}
}

func TestRenderUIContainerIsReadOnly(t *testing.T) {
	objs, err := Render(base())
	if err != nil {
		t.Fatal(err)
	}
	containers := at(byKind(t, objs)["StatefulSet"], "spec", "template", "spec", "containers").([]any)
	if len(containers) != 2 || containers[1].(obj)["name"] != UIContainerName {
		t.Fatalf("containers = %v", containers)
	}
	ui := containers[1].(obj)
	if at(ui["ports"].([]any)[0], "containerPort") != UIPort {
		t.Errorf("ports = %v", ui["ports"])
	}
	for _, vm := range ui["volumeMounts"].([]any) {
		if vm.(obj)["readOnly"] != true {
			t.Errorf("ui mount %v must be read-only", vm)
		}
	}
	if len(ui["volumeMounts"].([]any)) != 2 || ui["envFrom"] == nil {
		t.Errorf("ui mounts and env = %v", ui)
	}
	// The shell is process 1, and one that ignores TERM holds the pod for the whole grace period.
	if cmd := fmt.Sprint(ui["command"], ui["args"]); !strings.Contains(cmd, "trap 'exit 0' TERM") {
		t.Errorf("ui command = %s", cmd)
	}
}

func TestRenderOrchestratorResources(t *testing.T) {
	in := base()
	in.Resources = &kubekit.ContainerResources{
		Requests: map[string]string{"cpu": "250m", "memory": "256Mi"},
		Limits:   map[string]string{"cpu": "1", "memory": "512Mi"},
	}
	objs, err := Render(in)
	if err != nil {
		t.Fatal(err)
	}
	c := at(byKind(t, objs)["StatefulSet"], "spec", "template", "spec", "containers").([]any)[0].(obj)
	res, ok := c["resources"].(obj)
	if !ok {
		t.Fatalf("resources missing on factory container: %+v", c)
	}
	if at(res, "requests", "cpu") != "250m" || at(res, "limits", "memory") != "512Mi" {
		t.Fatalf("resources = %#v", res)
	}
}
