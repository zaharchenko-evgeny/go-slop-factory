package pod

import (
	"encoding/json"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/kubekit"
)

const teamTemplate = `
apiVersion: v1
kind: Pod
metadata:
  labels: {team: platform}
  annotations: {note: hi}
spec:
  serviceAccountName: agent-sa
  runtimeClassName: kata
  nodeSelector: {pool: agents}
  tolerations: [{key: gpu, operator: Exists}]
  imagePullSecrets: [{name: regcred}]
  volumes:
    - name: cache
      persistentVolumeClaim: {claimName: m2}
  initContainers:
    - {name: warm, image: busybox}
  containers:
    - name: agent
      image: ghcr.io/org/agent:1
      resources: {limits: {cpu: "2", memory: 4Gi}}
      envFrom: [{secretRef: {name: agent-keys}}]
      volumeMounts: [{name: cache, mountPath: /root/.m2}]
    - name: model
      image: ghcr.io/org/model:1
      volumeMounts: [{name: workspace, mountPath: /ws, readOnly: true}]
`

func render(t *testing.T, tmpl string, cfg Config, in PodInput) map[string]any {
	t.Helper()
	if cfg.Container == "" {
		cfg.Container = "agent"
	}
	tp, err := ParseTemplate([]byte(tmpl), cfg)
	if err != nil {
		t.Fatalf("ParseTemplate: %v", err)
	}
	raw, err := tp.Render(in)
	if err != nil {
		t.Fatal(err)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	return m
}

func containerNamed(spec map[string]any, name string) map[string]any {
	for _, c := range spec["containers"].([]any) {
		if m := c.(map[string]any); m["name"] == name {
			return m
		}
	}
	return nil
}

func TestRenderPassesTemplateThroughAndAddsOwnedFields(t *testing.T) {
	in := PodInput{Name: "factory-fx-r", Labels: map[string]string{"factory.name": "fx", "factory.run": "r"}, Annotations: map[string]string{"factory.run": "r"}}
	m := render(t, teamTemplate, Config{FactoryImage: "orch:1", Config: common.Config{Checkout: "container"}}, in)
	meta, spec := m["metadata"].(map[string]any), m["spec"].(map[string]any)
	if m["kind"] != "Pod" || m["apiVersion"] != "v1" || meta["name"] != "factory-fx-r" {
		t.Fatalf("header: %+v", m)
	}
	labels := meta["labels"].(map[string]any)
	if labels["team"] != "platform" || labels["factory.run"] != "r" || labels["factory.name"] != "fx" {
		t.Errorf("labels = %v", labels)
	}
	if meta["annotations"].(map[string]any)["note"] != "hi" {
		t.Errorf("template annotation lost")
	}
	for k, want := range map[string]any{"serviceAccountName": "agent-sa", "runtimeClassName": "kata", "restartPolicy": "Never", "automountServiceAccountToken": false} {
		if spec[k] != want {
			t.Errorf("spec.%s = %v, want %v", k, spec[k], want)
		}
	}
	for _, k := range []string{"nodeSelector", "tolerations", "imagePullSecrets"} {
		if spec[k] == nil {
			t.Errorf("spec.%s dropped", k)
		}
	}
	agent := containerNamed(spec, "agent")
	if agent["image"] != "ghcr.io/org/agent:1" || agent["resources"] == nil || agent["envFrom"] == nil {
		t.Errorf("agent container: %+v", agent)
	}
	if cmd := agent["command"].([]any); cmd[0] != "sh" || !strings.Contains(cmd[2].(string), "sleep 3600") || agent["args"] != nil {
		t.Errorf("command = %v", agent["command"])
	}
	if mounts := agent["volumeMounts"].([]any); len(mounts) != 4 {
		t.Errorf("mounts = %v", mounts)
	}
	if containerNamed(spec, "model")["volumeMounts"] == nil || len(spec["initContainers"].([]any)) != 2 {
		t.Errorf("sidecar or init containers not kept: %+v", spec)
	}
	vols := spec["volumes"].([]any)
	if len(vols) != 4 {
		t.Errorf("volumes = %v", vols)
	}
}

func TestRenderIsPureAndKeepsExplicitServiceAccountToken(t *testing.T) {
	tmpl := "kind: Pod\nspec:\n  automountServiceAccountToken: true\n  restartPolicy: OnFailure\n  containers:\n    - {name: agent, image: x}\n"
	tp, err := ParseTemplate([]byte(tmpl), Config{Container: "agent"})
	if err != nil {
		t.Fatal(err)
	}
	a, _ := tp.Render(PodInput{Name: "a"})
	b, _ := tp.Render(PodInput{Name: "a"})
	if string(a) != string(b) {
		t.Fatalf("render is not repeatable:\n%s\n%s", a, b)
	}
	var m map[string]any
	_ = json.Unmarshal(a, &m)
	spec := m["spec"].(map[string]any)
	if spec["automountServiceAccountToken"] != true || spec["restartPolicy"] != "OnFailure" {
		t.Fatalf("explicit values overwritten: %+v", spec)
	}
}

func TestRenderPodTemplateKindAndConfigImage(t *testing.T) {
	tmpl := "kind: PodTemplate\ntemplate:\n  metadata: {labels: {a: b}}\n  spec:\n    containers:\n      - {name: main}\n"
	m := render(t, tmpl, Config{Container: "main", Image: "cfg:1"}, PodInput{Name: "n"})
	if c := containerNamed(m["spec"].(map[string]any), "main"); c["image"] != "cfg:1" {
		t.Fatalf("container = %+v", c)
	}
	if m["metadata"].(map[string]any)["labels"].(map[string]any)["a"] != "b" {
		t.Fatal("PodTemplate metadata lost")
	}
}

func TestRenderMountsEmptyDirAtStateDir(t *testing.T) {
	m := render(t, "", Config{Image: "alpine/git"}, PodInput{Name: "n", StateDir: "/var/lib/factory/fx"})
	spec := m["spec"].(map[string]any)
	var mounted bool
	for _, mt := range containerNamed(spec, "agent")["volumeMounts"].([]any) {
		if mm := mt.(map[string]any); mm["name"] == "factory-state" && mm["mountPath"] == "/var/lib/factory/fx" {
			mounted = true
		}
	}
	var vol bool
	for _, v := range spec["volumes"].([]any) {
		if vv := v.(map[string]any); vv["name"] == "factory-state" && vv["emptyDir"] != nil {
			vol = true
		}
	}
	if !mounted || !vol {
		t.Fatalf("state emptyDir missing: mounted=%v volume=%v", mounted, vol)
	}
	bare := render(t, "", Config{Image: "alpine/git"}, PodInput{Name: "n"})
	if len(bare["spec"].(map[string]any)["volumes"].([]any)) != 2 {
		t.Fatal("no StateDir must add no state volume")
	}
}

func TestRenderBarePodFromImage(t *testing.T) {
	m := render(t, "", Config{Image: "alpine/git"}, PodInput{Name: "n"})
	c := containerNamed(m["spec"].(map[string]any), "agent")
	if c == nil || c["image"] != "alpine/git" {
		t.Fatalf("bare pod = %+v", m)
	}
}

func TestRenderMountsTheDefinitionConfigMap(t *testing.T) {
	items := []map[string]string{
		{"key": "factory.yaml", "path": "factory.yaml"},
		{"key": "roles--dev.md", "path": "roles/dev.md"},
	}
	m := render(t, teamTemplate, Config{Config: common.Config{Checkout: "container"}},
		PodInput{Name: "n", DefinitionName: "factory-fx-definition", DefinitionItems: items})
	spec := m["spec"].(map[string]any)
	var vol map[string]any
	for _, v := range spec["volumes"].([]any) {
		if vv := v.(map[string]any); vv["name"] == "definition" {
			vol = vv
		}
	}
	if vol == nil {
		t.Fatalf("no definition volume: %v", spec["volumes"])
	}
	cm := vol["configMap"].(map[string]any)
	if cm["name"] != "factory-fx-definition" || len(cm["items"].([]any)) != 2 {
		t.Fatalf("configMap = %v", cm)
	}
	if second := cm["items"].([]any)[1].(map[string]any); second["key"] != "roles--dev.md" || second["path"] != "roles/dev.md" {
		t.Errorf("items = %v", cm["items"])
	}
	var mount map[string]any
	for _, mt := range containerNamed(spec, "agent")["volumeMounts"].([]any) {
		if mm := mt.(map[string]any); mm["name"] == "definition" {
			mount = mm
		}
	}
	if mount == nil || mount["mountPath"] != kubekit.DefinitionDir || mount["readOnly"] != true {
		t.Fatalf("mount = %v", mount)
	}
	for _, mt := range containerNamed(spec, "model")["volumeMounts"].([]any) {
		if mm := mt.(map[string]any); mm["name"] == "definition" {
			t.Error("the definition mount belongs to the agent container only")
		}
	}
	bare := render(t, "", Config{Image: "alpine/git"}, PodInput{Name: "n"})
	if got := len(bare["spec"].(map[string]any)["volumes"].([]any)); got != 2 {
		t.Errorf("volumes = %d, want only the workspace and the tools root", got)
	}
}

func TestRenderOmitsFactoryBinInitContainerWhenTeamSetupIsStaged(t *testing.T) {
	items := []map[string]string{
		{"key": "factory.yaml", "path": "factory.yaml"},
		{"key": "setup.sh", "path": "setup.sh"},
	}
	m := render(t, "", Config{Image: "alpine/git", FactoryImage: "orch:1"},
		PodInput{Name: "n", StateDir: "/var/lib/factory/fx", DefinitionName: "factory-fx-definition", DefinitionItems: items, TeamSetup: true})
	spec := m["spec"].(map[string]any)
	if spec["initContainers"] != nil {
		t.Fatalf("TeamSetup must omit the factory-bin init container, got %v", spec["initContainers"])
	}
	for _, v := range spec["volumes"].([]any) {
		if name := v.(map[string]any)["name"]; name == factoryBinName {
			t.Fatalf("TeamSetup must omit the %s volume", factoryBinName)
		}
	}
	for _, mt := range containerNamed(spec, "agent")["volumeMounts"].([]any) {
		if name := mt.(map[string]any)["name"]; name == factoryBinName {
			t.Fatalf("TeamSetup must omit the %s mount", factoryBinName)
		}
	}
}

func TestParseTemplateRefusesOwnedFields(t *testing.T) {
	pod := func(meta, agent, extraSpec string) string {
		return "kind: Pod\nmetadata:\n" + meta + "\nspec:\n" + extraSpec + "\n  containers:\n    - name: agent\n      image: x\n" + agent + "\n"
	}
	cases := map[string]struct {
		tmpl string
		cfg  Config
		want string
	}{
		"name":               {pod("  name: mine", "", ""), Config{}, "metadata.name"},
		"generateName":       {pod("  generateName: mine-", "", ""), Config{}, "metadata.name"},
		"factory label":      {pod("  labels: {factory.run: x}", "", ""), Config{}, "reserved"},
		"part-of label":      {pod("  labels: {app.kubernetes.io/part-of: x}", "", ""), Config{}, "reserved"},
		"managed-by label":   {pod("  labels: {app.kubernetes.io/managed-by: x}", "", ""), Config{}, "reserved"},
		"factory annotation": {pod("  annotations: {factory.task: x}", "", ""), Config{}, "reserved"},
		"namespace":          {pod("  namespace: other", "", ""), Config{Namespace: "mine"}, "namespace"},
		"command":            {pod("  {}", "      command: [sleep]", ""), Config{}, "command and args"},
		"args":               {pod("  {}", "      args: [a]", ""), Config{}, "command and args"},
		"workspace mount":    {pod("  {}", "      volumeMounts: [{name: data, mountPath: /workspace}]", ""), Config{}, "/workspace"},
		"definition mount":   {pod("  {}", "      volumeMounts: [{name: data, mountPath: /etc/factory/definition}]", ""), Config{}, "definition volume"},
		"tools mount":        {pod("  {}", "      volumeMounts: [{name: data, mountPath: /opt/factory/tools}]", ""), Config{}, "executor"},
		"tools volume":       {pod("  {}", "", "  volumes: [{name: factory-tools, emptyDir: {}}]"), Config{}, "factory-tools"},
		"definition volume":  {pod("  {}", "", "  volumes: [{name: definition, configMap: {name: x}}]"), Config{}, "definition"},
		"workspace volume":   {pod("  {}", "", "  volumes: [{name: workspace, emptyDir: {}}]"), Config{}, "workspace"},
		"factory-state":      {pod("  {}", "", "  volumes: [{name: factory-state, emptyDir: {}}]"), Config{}, "factory-state"},
		"factory-bin":        {pod("  {}", "", "  volumes: [{name: factory-bin, emptyDir: {}}]"), Config{FactoryImage: "o"}, "factory-bin"},
		"init factory-bin":   {pod("  {}", "", "  initContainers: [{name: factory-bin, image: x}]"), Config{FactoryImage: "o"}, "factory-bin"},
		"missing container":  {pod("  {}", "", ""), Config{Container: "other"}, "no container named"},
		"no image":           {"kind: Pod\nspec:\n  containers: [{name: agent}]\n", Config{}, "no image"},
		"wrong kind":         {"kind: Deployment\nspec: {}\n", Config{}, "not Pod or PodTemplate"},
		"microvm":            {pod("  {}", "", ""), Config{Isolation: "microvm"}, "runtimeClassName"},
		"bare no image":      {"", Config{}, "image or pod_template"},
		"bad yaml":           {"kind: [", Config{}, "parse pod_template"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if tc.cfg.Container == "" {
				tc.cfg.Container = "agent"
			}
			if _, err := ParseTemplate([]byte(tc.tmpl), tc.cfg); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestMicrovmAcceptsRuntimeClassAndSetsIsolationCap(t *testing.T) {
	tmpl := "kind: Pod\nspec:\n  runtimeClassName: kata\n  containers: [{name: agent, image: x}]\n"
	e, err := NewWithRunner("fx", Config{Isolation: "microvm"}, []byte(tmpl), nil)
	if err != nil {
		t.Fatal(err)
	}
	if e.Caps().Isolation != "microvm" {
		t.Fatalf("caps = %+v", e.Caps())
	}
}

// A pod's tools root is an emptyDir: /opt/factory belongs to root in an image, so a non-root agent
// image could not install its tools there.
func TestRenderMountsAWritableToolsRoot(t *testing.T) {
	spec := render(t, "", Config{Image: "alpine/git"}, PodInput{Name: "n"})["spec"].(map[string]any)
	var mount map[string]any
	for _, mt := range containerNamed(spec, "agent")["volumeMounts"].([]any) {
		if mm := mt.(map[string]any); mm["mountPath"] == "/opt/factory/tools" {
			mount = mm
		}
	}
	if mount == nil || mount["name"] != "factory-tools" || mount["readOnly"] == true {
		t.Fatalf("tools mount = %v", mount)
	}
	for _, v := range spec["volumes"].([]any) {
		if vv := v.(map[string]any); vv["name"] == "factory-tools" && vv["emptyDir"] != nil {
			return
		}
	}
	t.Fatalf("tools volume is not an emptyDir: %v", spec["volumes"])
}
