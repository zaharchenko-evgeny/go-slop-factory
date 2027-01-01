package pod

import (
	"archive/tar"
	"bytes"
	"errors"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"gopkg.in/yaml.v3"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/kubekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

func isDNS1123(s string) bool {
	if s == "" || len(s) > 63 || s[0] == '-' || s[len(s)-1] == '-' {
		return false
	}
	for _, r := range s {
		if !(r >= 'a' && r <= 'z' || r >= '0' && r <= '9' || r == '-') {
			return false
		}
	}
	return true
}

func TestNamesAreDNS1123AndShort(t *testing.T) {
	long := strings.Repeat("very-long-task-key-", 8)
	cases := map[string]string{
		"plain":       podName("fx", "run-1"),
		"upper":       podName("Fx", "RUN_1"),
		"unicode":     podName("fx", "задача"),
		"long":        podName("fx", long),
		"long exec":   podName(long, "r"),
		"task":        taskPodName("fx", "env-t1"),
		"task long":   taskPodName("fx", long),
		"edge dashes": podName("fx", "--x--"),
	}
	for name, got := range cases {
		if !isDNS1123(got) {
			t.Errorf("%s: %q is not DNS-1123 within 63 chars", name, got)
		}
	}
	if podName("fx", "run-1") != "factory-fx-run-1" {
		t.Errorf("clean names must stay readable: %q", podName("fx", "run-1"))
	}
	if podName("fx", "A") == podName("fx", "a") || podName("fx", "a_b") == podName("fx", "a-b") {
		t.Error("lossy sanitising must not merge distinct ids")
	}
	if podName("fx", long+"1") == podName("fx", long+"2") {
		t.Error("cut names must keep distinct hashes")
	}
	if podName("fx", "r") != podName("fx", "r") {
		t.Error("naming must be stable")
	}
}

func TestLabelValue(t *testing.T) {
	if labelValue("env-t1.a_b") != "env-t1.a_b" {
		t.Error("valid label value changed")
	}
	for _, bad := range []string{"has space", strings.Repeat("a", 64), "-x", "x-", "a/b"} {
		if got := labelValue(bad); !isLabelValue(got) || got == bad {
			t.Errorf("labelValue(%q) = %q", bad, got)
		}
	}
}

func decode(t *testing.T, src string) kubekit.PodConfig {
	t.Helper()
	var ec runtimekit.ExecutorConfig
	if err := yaml.Unmarshal([]byte(src), &ec); err != nil {
		t.Fatal(err)
	}
	var c kubekit.PodConfig
	if err := ec.Decode(&c); err != nil {
		t.Fatal(err)
	}
	return c
}

func TestConfigDecodeAndDefaults(t *testing.T) {
	c := decode(t, `
type: pod
namespace: agents
context: kind-gsf
image: img
pod_template: pod.yaml
container: main
isolation: container
factory_image: orch:1
timeout: 600
reuse: true
reuse_ttl: 2h
env: [A=1]
secrets: {K: HOST}
queue_timeout: 90
evict_after: 10
`)
	if c.Namespace != "agents" || c.Context != "kind-gsf" || c.Image != "img" || c.PodTemplate != "pod.yaml" || c.Container != "main" ||
		c.FactoryImage != "orch:1" || c.TimeoutSec != 600 || !c.Reuse || c.ReuseTTL != "2h" || c.QueueTimeoutSec != 90 || c.EvictAfterSec != 10 || c.Secrets["K"] != "HOST" {
		t.Fatalf("decoded %+v", c)
	}
	d := decode(t, "type: pod\nimage: img\n")
	if err := normalize(&d); err != nil {
		t.Fatal(err)
	}
	if d.Checkout != "container" || d.Container != "agent" || d.Isolation != "container" || d.QueueTimeoutSec != 3600 || d.EvictAfterSec != 30 {
		t.Fatalf("defaults %+v", d)
	}
}

func TestConfigRefusals(t *testing.T) {
	cases := map[string]struct{ src, want string }{
		"host checkout":     {"image: i\ncheckout: host", "host worktrees"},
		"network none":      {"image: i\nnetwork: {mode: none}", "network_enforced"},
		"network allow":     {"image: i\nnetwork: {mode: allowlist, allow: [10.0.0.0/8]}", "network_enforced"},
		"allow host":        {"image: i\nnetwork_enforced: true\nnetwork: {mode: allowlist, allow: [example.com]}", "Cilium"},
		"allow host port":   {"image: i\nnetwork_enforced: true\nnetwork: {mode: allowlist, allow: ['example.com:443']}", "Cilium"},
		"allow bad port":    {"image: i\nnetwork_enforced: true\nnetwork: {mode: allowlist, allow: ['10.0.0.0/8:99999']}", "port"},
		"none with allow":   {"image: i\nnetwork_enforced: true\nnetwork: {mode: none, allow: [10.0.0.0/8]}", "mode none"},
		"bad mode":          {"image: i\nnetwork_enforced: true\nnetwork: {mode: wide}", "invalid network mode"},
		"bad isolation":     {"image: i\nisolation: vm", "isolation"},
		"microvm":           {"image: i\nisolation: microvm", "runtimeClassName"},
		"ttl without reuse": {"image: i\nreuse_ttl: 1h", "reuse"},
		"no image":          {"namespace: x", "image or pod_template"},
		"neg queue":         {"image: i\nqueue_timeout: -1", "queue_timeout"},
		"neg evict":         {"image: i\nevict_after: -1", "evict_after"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			var ec runtimekit.ExecutorConfig
			if err := yaml.Unmarshal([]byte("type: pod\n"+tc.src), &ec); err != nil {
				t.Fatal(err)
			}
			if _, err := New("fx", ec); err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestNewReadsTemplateRelativeToBaseDir(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "pod.yaml"), []byte("kind: Pod\nspec:\n  containers: [{name: agent, image: x}]\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	ec := runtimekit.ExecutorConfig{Type: Type, Config: map[string]any{"pod_template": "pod.yaml"}, BaseDir: dir}
	if _, err := New("fx", ec); err != nil {
		t.Fatal(err)
	}
	ec.Config["pod_template"] = "missing.yaml"
	if _, err := New("fx", ec); err == nil || !strings.Contains(err.Error(), "read pod_template") {
		t.Fatalf("err = %v", err)
	}
	ec.Config["pod_template"] = "pod.yaml"
	ec.Config["checkout"] = "host"
	if _, err := New("fx", ec); err == nil {
		t.Fatal("host checkout must be refused at decode")
	}
}

func TestWriteTarFollowsLinksAndSkipsDangling(t *testing.T) {
	src := t.TempDir()
	if err := os.MkdirAll(filepath.Join(src, "sub"), 0o755); err != nil {
		t.Fatal(err)
	}
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	must(os.WriteFile(filepath.Join(src, "a.txt"), []byte("A"), 0o640))
	must(os.WriteFile(filepath.Join(src, "sub", "b.txt"), []byte("B"), 0o755))
	target := filepath.Join(src, "a.txt")
	must(os.Symlink(target, filepath.Join(src, "link.txt")))
	must(os.Symlink("/nonexistent", filepath.Join(src, "dangling")))

	var buf bytes.Buffer
	must(writeTar(&buf, []string{src, ""}, []memFile{{Path: "/run/secret.sh", Data: []byte("x"), Mode: 0o600}}))
	got, modes := map[string]string{}, map[string]int64{}
	tr := tar.NewReader(&buf)
	for {
		h, err := tr.Next()
		if errors.Is(err, io.EOF) {
			break
		}
		must(err)
		if h.Typeflag == tar.TypeReg {
			b, err := io.ReadAll(tr)
			must(err)
			got[h.Name], modes[h.Name] = string(b), h.Mode
		}
	}
	for rel, want := range map[string]string{
		strings.TrimPrefix(src, "/") + "/a.txt":     "A",
		strings.TrimPrefix(src, "/") + "/sub/b.txt": "B",
		strings.TrimPrefix(src, "/") + "/link.txt":  "A", // links are followed
		"run/secret.sh": "x",
	} {
		if got[rel] != want {
			t.Errorf("%s = %q; want %q", rel, got[rel], want)
		}
	}
	if _, ok := got[strings.TrimPrefix(src, "/")+"/dangling"]; ok {
		t.Error("dangling link must be skipped")
	}
	if modes["run/secret.sh"] != 0o600 {
		t.Errorf("secret mode = %o", modes["run/secret.sh"])
	}
}

func TestEnvScriptQuotesAndRejectsBadNames(t *testing.T) {
	b, err := envScript(map[string]string{"B": "it's\nmulti", "A": "1"})
	if err != nil || string(b) != "export A='1'\nexport B='it'\"'\"'s\nmulti'\n" {
		t.Fatalf("env = %q, %v", b, err)
	}
	if _, err := envScript(map[string]string{"A-B": "x"}); err == nil {
		t.Fatal("bad name must fail")
	}
}

func TestLauncherAndScriptsAreWellFormed(t *testing.T) {
	ws := runtimekit.Workspace{RunID: "r", ConfigDir: "/o/cfg"}
	l := string(launcher(ws, "/workspace/app", common.WrapPrompt(runtimekit.AgentCmd{Binary: "ag", Args: []string{"a b"}, PromptFile: "/o/cfg/p.md"}, ""), false))
	for _, want := range []string{"( cd '/workspace/app' && exec 'sh' '-c'", "'a b'", "> '/o/cfg/agent.log' 2>&1", "mv '/o/cfg/exit.tmp' '/o/cfg/exit'", ". '/o/cfg/secrets.sh'"} {
		if !strings.Contains(l, want) {
			t.Errorf("launcher lacks %q:\n%s", want, l)
		}
	}
	if !strings.Contains(followScript(ws, 42), "off=42") {
		t.Error("follow offset missing")
	}
	if runDir(runtimekit.Workspace{RunID: "r"}) != "/tmp/factory-r" {
		t.Error("run dir fallback")
	}
}

func TestFactoryImageDefaultsToEnvironment(t *testing.T) {
	t.Setenv("FACTORY_IMAGE", "orch:1")
	e, err := New("fx", runtimekit.ExecutorConfig{Type: "pod", Config: map[string]any{"image": "alpine/git"}})
	if err != nil {
		t.Fatal(err)
	}
	if e.cfg.FactoryImage != "orch:1" {
		t.Fatalf("factory_image = %q, want $FACTORY_IMAGE", e.cfg.FactoryImage)
	}
	e, err = New("fx", runtimekit.ExecutorConfig{Type: "pod", Config: map[string]any{"image": "alpine/git", "factory_image": "mine:2"}})
	if err != nil || e.cfg.FactoryImage != "mine:2" {
		t.Fatalf("explicit factory_image must win: %v %q", err, e.cfg.FactoryImage)
	}
}

// The script runs in a real shell on the process group of a real child.
func TestStopAgentsScriptEndsAnAgentNobodyRemembers(t *testing.T) {
	agent := exec.Command("sh", "-c", "sleep 60 & wait")
	agent.SysProcAttr = &syscall.SysProcAttr{Setpgid: true}
	if err := agent.Start(); err != nil {
		t.Fatal(err)
	}
	ended := make(chan error, 1)
	go func() { ended <- agent.Wait() }()
	dir := t.TempDir()
	record := filepath.Join(dir, "r1")
	if err := os.WriteFile(record, []byte(strconv.Itoa(agent.Process.Pid)+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for range 2 { // the second time nothing is left
		if out, err := exec.Command("sh", "-c", stopAgentsScript(dir)).CombinedOutput(); err != nil {
			t.Fatalf("%v: %s", err, out)
		}
	}
	select {
	case <-ended:
	case <-time.After(10 * time.Second):
		_ = syscall.Kill(-agent.Process.Pid, syscall.SIGKILL)
		t.Fatal("the agent still runs")
	}
	if _, err := os.Stat(record); !errors.Is(err, os.ErrNotExist) {
		t.Errorf("the record is still there: %v", err)
	}
}
