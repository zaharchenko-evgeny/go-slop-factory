package pod

import (
	"context"
	"encoding/json"
	"errors"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/kubekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

func writeTeamDefinition(t *testing.T, extra map[string]string) string {
	t.Helper()
	dir := t.TempDir()
	files := map[string]string{
		"factory.yaml":             "name: fx\n",
		"roles/dev.md":             "# dev\n",
		runtimekit.TeamSetupScript: "#!/bin/sh\necho /opt/factory/engine/bin\n",
	}
	for p, body := range extra {
		files[p] = body
	}
	for p, body := range files {
		full := filepath.Join(dir, p)
		if err := os.MkdirAll(filepath.Dir(full), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(full, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir
}

// Staging a team definition with setup.sh mounts the definition ConfigMap read-only at
// /etc/factory/definition (including setup.sh), omits the legacy factory-bin init container without
// adding another setup container, records the resolved team revision, and keeps the orchestrator's
// journal strictly outside the disposable agent pod.
func TestTeamSetupStagesReadOnlyOmitsFactoryBinInitAndExcludesJournal(t *testing.T) {
	ctx := context.Background()
	k := newFakeKube(t)
	e := newExec(t, kubekit.PodConfig{FactoryImage: "orch:1"}, k)
	e.getenv = func(string) string { return "factory" }
	e.definitionDir = writeTeamDefinition(t, nil)

	sp := specFor(t, "r1")
	sp.EnvironmentName = "main"
	sp.Resolved = &runtimekit.Resolved{Revision: "rev-abc123", DefinitionDir: e.definitionDir}
	if err := os.WriteFile(filepath.Join(sp.StateDir, "journal.db"), []byte("sqlite-journal"), 0o600); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(sp.ConfigDir, 0o755); err != nil {
		t.Fatal(err)
	}

	ws, err := e.Prepare(ctx, sp)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "claude"}); err != nil {
		t.Fatal(err)
	}

	p := k.pod("factory-fx-r1")
	if p == nil {
		t.Fatal("pod not created")
	}
	if p.annotations[annTeamRevision] != "rev-abc123" {
		t.Errorf("team revision annotation = %q, want rev-abc123", p.annotations[annTeamRevision])
	}
	spec := p.manifest["spec"].(map[string]any)
	if spec["initContainers"] != nil {
		t.Fatalf("expected no init containers when setup.sh is staged, got %v", spec["initContainers"])
	}
	if cs := spec["containers"].([]any); len(cs) != 1 {
		t.Fatalf("expected only the existing agent container, got %d containers", len(cs))
	}
	volumes, mounts := renderedVolumes(t, e, common.Entry{Spec: sp})
	if volumes[factoryBinName] != nil || mounts[factoryBinName] != nil {
		t.Fatalf("factory-bin volume/mount must be omitted when setup.sh is staged: %v %v", volumes[factoryBinName], mounts[factoryBinName])
	}
	defMount := mounts[definitionVolume]
	if defMount == nil || defMount["mountPath"] != kubekit.DefinitionDir || defMount["readOnly"] != true {
		t.Fatalf("definition mount = %v, want read-only at %s", defMount, kubekit.DefinitionDir)
	}
	cm := volumes[definitionVolume]["configMap"].(map[string]any)
	var hasSetup bool
	for _, it := range cm["items"].([]any) {
		item := it.(map[string]any)
		if item["key"] == runtimekit.TeamSetupScript && item["path"] == runtimekit.TeamSetupScript {
			hasSetup = true
		}
	}
	if !hasSetup {
		t.Fatalf("definition ConfigMap items lack setup.sh: %v", cm["items"])
	}
	for name, v := range volumes {
		if v["persistentVolumeClaim"] != nil || v["hostPath"] != nil {
			t.Fatalf("volume %q must not mount a PVC or hostPath into a disposable agent pod: %v", name, v)
		}
	}
	if stateVol := volumes[stateVolume]; stateVol == nil || stateVol["emptyDir"] == nil {
		t.Fatalf("state volume must be an emptyDir, got %v", stateVol)
	}
	for uploaded := range p.uploadData {
		if strings.Contains(uploaded, "journal") {
			t.Fatalf("journal file uploaded into disposable pod: %q", uploaded)
		}
	}
}

// When setup.sh is staged, it runs inside the existing agent container after checkout and before
// the environment warm-up script, the agent CLI check, and the NetworkPolicy.
func TestTeamSetupRunsInAgentContainerBeforePolicyAndEnvSetup(t *testing.T) {
	ctx := context.Background()
	k := newFakeKube(t)
	shell := &scriptLog{}
	k.shellOut = shell.run
	e := newExec(t, kubekit.PodConfig{
		FactoryImage: "orch:1", NetworkEnforced: true,
		Config: common.Config{Network: core.NetworkPolicy{Mode: "allowlist", Allow: []string{"10.0.0.0/8"}}},
	}, k)
	e.getenv = func(string) string { return "factory" }
	e.definitionDir = writeTeamDefinition(t, map[string]string{"scripts/warmup.sh": "echo warmup\n"})

	sp := specFor(t, "r1", core.RepoSpec{Name: "app", URL: "https://example.com/app.git", Write: true})
	sp.EnvironmentName = "main"
	sp.Environment.Setup = "scripts/warmup.sh"
	ws, err := e.Prepare(ctx, sp)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "claude"}); err != nil {
		t.Fatalf("Start: %v", err)
	}

	checkout := shell.find("git ")
	teamSetup := shell.find("#op:team-setup")
	envSetup := shell.find("scripts/warmup.sh")
	cliCheck := shell.find("command -v 'claude'")
	if checkout < 0 || teamSetup < 0 || envSetup < 0 || cliCheck < 0 {
		t.Fatalf("missing expected scripts: checkout=%d teamSetup=%d envSetup=%d cliCheck=%d\n%q", checkout, teamSetup, envSetup, cliCheck, shell.scripts)
	}
	if !(checkout < teamSetup && teamSetup < envSetup && envSetup < cliCheck) {
		t.Fatalf("wrong order: checkout=%d teamSetup=%d envSetup=%d cliCheck=%d", checkout, teamSetup, envSetup, cliCheck)
	}
	for _, want := range []string{
		"FACTORY_ENV='main'",
		"FACTORY_SKILLS_DIR=''",
		"sh '/etc/factory/definition/setup.sh'",
		"ln -s '/opt/factory/tools' \"$_cache/factory/tools\"",
	} {
		if !strings.Contains(shell.scripts[teamSetup], want) {
			t.Errorf("team setup script lacks %q:\n%s", want, shell.scripts[teamSetup])
		}
	}
	if !strings.Contains(shell.scripts[envSetup], setupPath(ws)) || !strings.Contains(shell.scripts[cliCheck], setupPath(ws)) {
		t.Errorf("env setup and CLI check must source %s", setupPath(ws))
	}

	calls := k.callStrings()
	setupCall, policyCall, launchCall := -1, -1, -1
	for i, c := range calls {
		switch {
		case setupCall < 0 && strings.Contains(c, "#op:team-setup"):
			setupCall = i
		case policyCall < 0 && strings.Contains(c, "apply -f -"):
			policyCall = i
		case launchCall < 0 && strings.Contains(c, "#op:launch"):
			launchCall = i
		}
	}
	if setupCall < 0 || policyCall < 0 || launchCall < 0 || !(setupCall < policyCall && policyCall < launchCall) {
		t.Fatalf("call order wrong: setup=%d policy=%d launch=%d", setupCall, policyCall, launchCall)
	}

	runSh := k.pod("factory-fx-r1").uploadData[strings.TrimPrefix(launcherPath(ws), "/")]
	if !strings.Contains(runSh, setupPath(ws)) {
		t.Errorf("launcher does not source %s:\n%s", setupPath(ws), runSh)
	}
	if strings.Contains(runSh, factoryBinDir) {
		t.Errorf("launcher must not add legacy %s when setup.sh is staged:\n%s", factoryBinDir, runSh)
	}
}

// Under network.mode: none, team setup runs with FACTORY_OFFLINE=1; a failing setup.sh aborts
// Start before the agent launches and deletes the newly created pod.
func TestTeamSetupOfflineAndFailureCleansUpPod(t *testing.T) {
	ctx := context.Background()
	k := newFakeKube(t)
	var seenScript string
	k.shellOut = func(_, script string) (string, error) {
		if strings.HasPrefix(script, "#op:team-setup") {
			seenScript = script
			return "", errors.New("setup: FACTORY_OFFLINE is set and engine 0.2.0 is not cached")
		}
		return "", nil
	}
	e := newExec(t, kubekit.PodConfig{
		FactoryImage: "orch:1", NetworkEnforced: true,
		Config: common.Config{Network: core.NetworkPolicy{Mode: "none"}},
	}, k)
	e.getenv = func(string) string { return "factory" }
	e.definitionDir = writeTeamDefinition(t, nil)

	sp := specFor(t, "r1")
	sp.EnvironmentName = "main"
	ws, err := e.Prepare(ctx, sp)
	if err != nil {
		t.Fatal(err)
	}
	_, err = e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "claude"})
	if err == nil || !strings.Contains(err.Error(), "run team setup") || !strings.Contains(err.Error(), "FACTORY_OFFLINE") {
		t.Fatalf("err = %v, want team setup offline failure", err)
	}
	if !strings.Contains(seenScript, "FACTORY_OFFLINE='1'") {
		t.Fatalf("team setup under network none lacked FACTORY_OFFLINE='1':\n%s", seenScript)
	}
	if k.countCalls("#op:launch") != 0 {
		t.Fatal("agent must not launch after a failed team setup")
	}
	if k.pod("factory-fx-r1") != nil {
		t.Fatal("created pod leaked after a failed team setup")
	}
}

// Execute the generated teamSetupScript and launcher with a real POSIX /bin/sh to verify quoting,
// the /opt/factory/tools symlink, setup-dirs generation, and PATH precedence.
func TestTeamSetupScriptExecutesWithRealShellAndSetsLauncherPath(t *testing.T) {
	root := t.TempDir()
	defDir := filepath.Join(root, "def")
	toolsRoot := filepath.Join(root, "tools")
	stateDir := filepath.Join(root, "state")
	runCfg := filepath.Join(stateDir, "runs", "r1", "config")
	workDir := filepath.Join(root, "work")
	engineBin := filepath.Join(root, "engine's bin")
	toolBin := filepath.Join(toolsRoot, "mytool", "hash1", "bin")
	for _, d := range []string{defDir, toolBin, runCfg, workDir, engineBin} {
		if err := os.MkdirAll(d, 0o755); err != nil {
			t.Fatal(err)
		}
	}
	for p, body := range map[string]string{
		filepath.Join(engineBin, "factory"): "#!/bin/sh\necho trusted-factory\n",
		filepath.Join(toolBin, "myagent"):   "#!/bin/sh\necho \"$(factory)|$(command -v myagent)|$FACTORY_ENV|$FACTORY_NODE\"\n",
		filepath.Join(defDir, runtimekit.TeamSetupScript): `#!/bin/sh
set -eu
test "$FACTORY_ENV" = "main"
test -z "$FACTORY_SKILLS_DIR"
test -L "$XDG_CACHE_HOME/factory/tools"
printf '%s\n%s\n' ` + common.ShQuote(engineBin) + ` ` + common.ShQuote(toolBin) + `
`,
	} {
		if err := os.WriteFile(p, []byte(body), 0o755); err != nil {
			t.Fatal(err)
		}
	}

	sp := runtimekit.WorkspaceSpec{RunID: "r1", EnvironmentName: "main", StateDir: stateDir}
	ws := runtimekit.Workspace{RunID: "r1", ConfigDir: runCfg, WorkDir: workDir}
	envBytes, err := envScript(map[string]string{"FACTORY_ENV": "main", "FACTORY_NODE": "dev"})
	if err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(envPath(ws), envBytes, 0o600); err != nil {
		t.Fatal(err)
	}

	// Substitute the in-pod constant roots with temp paths so we can run the exact script locally.
	rewrite := func(s string) string {
		s = strings.ReplaceAll(s, kubekit.DefinitionDir, defDir)
		return strings.ReplaceAll(s, common.ContainerToolsRoot, toolsRoot)
	}
	setupSh := rewrite(teamSetupScript(sp, ws, false))
	cmd := exec.Command("sh", "-c", setupSh)
	cmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + root}
	if out, err := cmd.CombinedOutput(); err != nil {
		t.Fatalf("teamSetupScript failed: %v\n%s\nscript:\n%s", err, out, setupSh)
	}

	runBytes := []byte(rewrite(string(launcher(ws, workDir, []string{"myagent"}, false))))
	if err := os.WriteFile(launcherPath(ws), runBytes, 0o755); err != nil {
		t.Fatal(err)
	}
	runCmd := exec.Command("sh", launcherPath(ws))
	runCmd.Env = []string{"PATH=" + os.Getenv("PATH"), "HOME=" + root}
	if out, err := runCmd.CombinedOutput(); err != nil {
		t.Fatalf("launcher failed: %v\n%s", err, out)
	}
	gotLog, err := os.ReadFile(logPath(ws))
	if err != nil {
		t.Fatal(err)
	}
	wantLog := "trusted-factory|" + filepath.Join(toolBin, "myagent") + "|main|dev\n"
	if string(gotLog) != wantLog {
		t.Fatalf("agent log = %q, want %q", string(gotLog), wantLog)
	}
	gotExit, err := os.ReadFile(exitPath(ws))
	if err != nil || strings.TrimSpace(string(gotExit)) != "0" {
		t.Fatalf("exit file = %q, %v", string(gotExit), err)
	}
}

// Namespace placement decides whether the pod mounts the definition ConfigMap and runs setup.sh:
// same namespace mounts and runs it (omitting factory-bin); another namespace or outside the
// cluster skips it and still checks the agent CLI.
func TestTeamSetupNamespacePlacement(t *testing.T) {
	ctx := context.Background()
	defDir := writeTeamDefinition(t, nil)
	cases := map[string]struct {
		podNS        string
		cfgNS        string
		wantDefMount bool
		wantSetup    bool
	}{
		"same namespace implicit": {podNS: "factory", cfgNS: "", wantDefMount: true, wantSetup: true},
		"same namespace explicit": {podNS: "factory", cfgNS: "factory", wantDefMount: true, wantSetup: true},
		"different namespace":     {podNS: "factory", cfgNS: "agents", wantDefMount: false, wantSetup: false},
		"outside cluster":         {podNS: "", cfgNS: "agents", wantDefMount: false, wantSetup: false},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			k := newFakeKube(t)
			shell := &scriptLog{}
			k.shellOut = shell.run
			e := newExec(t, kubekit.PodConfig{Namespace: tc.cfgNS, FactoryImage: "orch:1"}, k)
			e.getenv = func(key string) string {
				if key == "POD_NAMESPACE" {
					return tc.podNS
				}
				return ""
			}
			e.definitionDir = defDir
			sp := specFor(t, "r1")
			sp.EnvironmentName = "main"
			ws, err := e.Prepare(ctx, sp)
			if err != nil {
				t.Fatal(err)
			}
			if _, err := e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "claude"}); err != nil {
				t.Fatalf("Start: %v", err)
			}
			p := k.pod("factory-fx-r1")
			spec := p.manifest["spec"].(map[string]any)
			volumes, mounts := renderedVolumes(t, e, common.Entry{Spec: sp})
			if got := volumes[definitionVolume] != nil && mounts[definitionVolume] != nil; got != tc.wantDefMount {
				t.Errorf("definition mounted = %v, want %v", got, tc.wantDefMount)
			}
			if got := shell.find("#op:team-setup") >= 0; got != tc.wantSetup {
				t.Errorf("team setup ran = %v, want %v", got, tc.wantSetup)
			}
			if tc.wantSetup && spec["initContainers"] != nil {
				t.Errorf("initContainers must be omitted when setup.sh runs: %v", spec["initContainers"])
			}
			if shell.find("command -v 'claude'") < 0 {
				t.Errorf("agent CLI check skipped: %q", shell.scripts)
			}
		})
	}
}

// Reusing one pod across nodes gives the next node fresh FACTORY_* env vars for synchronous
// `factory outcome` reporting, its own run dir and setup-path, and no stale context from the
// previous node. Neither run carries outcome.json or FACTORY_OUT.
func TestReusedPodGivesNextNodeFreshOutcomeEnvAndNoStaleContext(t *testing.T) {
	ctx := context.Background()
	k := newFakeKube(t)
	shell := &scriptLog{}
	k.shellOut = shell.run
	e := newExec(t, kubekit.PodConfig{
		FactoryImage: "orch:1",
		Config:       common.Config{Checkout: "container", Reuse: true},
	}, k)
	e.getenv = func(string) string { return "factory" }
	e.definitionDir = writeTeamDefinition(t, nil)
	repo := core.RepoSpec{Name: "app", URL: "https://example.com/app.git", Write: true}
	sharedState := t.TempDir()

	runNode := func(id, node, stage string, extraEnv map[string]string) runtimekit.Workspace {
		t.Helper()
		runBase := filepath.Join(sharedState, "tasks", "env-t1", "runs", id)
		sp := runtimekit.WorkspaceSpec{
			FactoryName: "fx", RunID: core.RunID(id), Branch: "factory/t-1", StateDir: sharedState,
			TaskKey: "env-t1", EnvironmentName: "main",
			Environment:   core.EnvironmentSpec{Repos: []core.RepoSpec{repo}},
			SkillsDir:     filepath.Join(runBase, "skills"),
			ConfigDir:     filepath.Join(runBase, "cfg"),
			DefinitionDir: e.definitionDir,
			Restore:       id != "r1",
		}
		ws, err := e.Prepare(ctx, sp)
		if err != nil {
			t.Fatal(err)
		}
		env := map[string]string{
			"FACTORY_DIR":     kubekit.DefinitionDir,
			"FACTORY_SURFACE": "cluster",
			"FACTORY_ENV":     "main",
			"FACTORY_TASK":    "42",
			"FACTORY_TRACKER": "github",
			"FACTORY_NODE":    node,
			"FACTORY_STAGE":   stage,
			"FACTORY_RUN_ID":  id,
		}
		for key, v := range extraEnv {
			env[key] = v
		}
		if _, err := e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "claude", Env: env}); err != nil {
			t.Fatalf("Start %s: %v", id, err)
		}
		if out, err := e.Collect(ctx, ws); err != nil || out.State != core.RunStateSucceeded {
			t.Fatalf("Collect %s = %+v, %v", id, out, err)
		}
		if err := e.Teardown(ctx, ws.RunID); err != nil {
			t.Fatalf("Teardown %s: %v", id, err)
		}
		return ws
	}

	ws1 := runNode("r1", "dev", "in-progress", map[string]string{"DEV_ONLY": "from-dev"})
	ws2 := runNode("r2", "review", "in-review", nil)

	if got := k.countCalls("create -f -"); got != 1 {
		t.Fatalf("pod creates = %d, want 1 reused pod", got)
	}
	p := k.pod("factory-fx-task-env-t1")
	if p == nil {
		t.Fatal("reused task pod missing")
	}
	if p.manifest["spec"].(map[string]any)["initContainers"] != nil {
		t.Fatal("reused pod with setup.sh must have no factory-bin init container")
	}

	env2 := p.uploadData[strings.TrimPrefix(envPath(ws2), "/")]
	for _, want := range []string{
		"export FACTORY_DIR='/etc/factory/definition'\n",
		"export FACTORY_SURFACE='cluster'\n",
		"export FACTORY_ENV='main'\n",
		"export FACTORY_TASK='42'\n",
		"export FACTORY_TRACKER='github'\n",
		"export FACTORY_NODE='review'\n",
		"export FACTORY_STAGE='in-review'\n",
		"export FACTORY_RUN_ID='r2'\n",
	} {
		if !strings.Contains(env2, want) {
			t.Errorf("second node env lacks %q:\n%s", want, env2)
		}
	}
	for _, stale := range []string{"DEV_ONLY", "in-progress", "FACTORY_NODE='dev'", "FACTORY_RUN_ID='r1'"} {
		if strings.Contains(env2, stale) {
			t.Errorf("second node env carries stale %q:\n%s", stale, env2)
		}
	}

	run2 := p.uploadData[strings.TrimPrefix(launcherPath(ws2), "/")]
	if !strings.Contains(run2, envPath(ws2)) || !strings.Contains(run2, setupPath(ws2)) {
		t.Errorf("second node launcher does not source its own env and setup-path:\n%s", run2)
	}
	if strings.Contains(run2, envPath(ws1)) || strings.Contains(run2, setupPath(ws1)) {
		t.Errorf("second node launcher references first node's files:\n%s", run2)
	}

	banned := []string{"outcome" + ".json", "FACTORY_" + "OUT"}
	for _, text := range append([]string{env2, run2}, shell.scripts...) {
		for _, needle := range banned {
			if strings.Contains(text, needle) {
				t.Errorf("found retired %q in %q", needle, text)
			}
		}
	}
}

// Non-test pod executor sources and docs must not reference the retired outcome.json or FACTORY_OUT.
func TestNoOutcomeJSONOrFactoryOutReferencesInPodPackage(t *testing.T) {
	banned := []string{"outcome" + ".json", "FACTORY_" + "OUT"}
	paths := []string{filepath.Join("..", "doc_pod.md")}
	entries, err := os.ReadDir(".")
	if err != nil {
		t.Fatal(err)
	}
	for _, e := range entries {
		if strings.HasSuffix(e.Name(), ".go") && !strings.HasSuffix(e.Name(), "_test.go") {
			paths = append(paths, e.Name())
		}
	}
	for _, p := range paths {
		raw, err := os.ReadFile(p)
		if err != nil {
			t.Fatal(err)
		}
		for _, needle := range banned {
			if strings.Contains(string(raw), needle) {
				t.Errorf("%s contains retired %q", p, needle)
			}
		}
	}
}

// Per-environment tool images (.factory-images.json, #30) coordinate cleanly with staged setup.sh:
// the pod runs the deployed tool image with no tools emptyDir hiding /opt/factory/tools, omits the
// factory-bin init container, mounts setup.sh read-only without .factory-images.json in items, and
// runs setup.sh with $_cache/factory/tools linked to /opt/factory/tools.
func TestTeamSetupCoordinatesWithToolImages(t *testing.T) {
	ctx := context.Background()
	k := newFakeKube(t)
	shell := &scriptLog{}
	k.shellOut = shell.run

	data := map[string]string{}
	if _, err := kubekit.AddImages(data, nil, map[string]string{"main": "reg.example/team/factory-fx-main:abc"}); err != nil {
		t.Fatal(err)
	}
	defDir := writeTeamDefinition(t, map[string]string{kubekit.ImagesKey: data[kubekit.ImagesKey]})

	e := newExec(t, kubekit.PodConfig{Registry: "reg.example/team", FactoryImage: "orch:1"}, k)
	e.getenv = func(string) string { return "factory" }
	e.definitionDir = defDir

	sp := toolSpecFor(t, "main")
	raw, err := e.podManifest("pod-1", common.Entry{Spec: sp}, "r1")
	if err != nil {
		t.Fatal(err)
	}
	if got := agentImage(t, raw); got != "reg.example/team/factory-fx-main:abc" {
		t.Errorf("agent image = %q, want deployed tool image", got)
	}
	var m map[string]any
	if err := json.Unmarshal(raw, &m); err != nil {
		t.Fatal(err)
	}
	spec := m["spec"].(map[string]any)
	if spec["initContainers"] != nil {
		t.Fatalf("expected no factory-bin init container with setup.sh: %v", spec["initContainers"])
	}
	volumes, mounts := renderedVolumes(t, e, common.Entry{Spec: sp})
	if volumes[toolsVolume] != nil || mounts[toolsVolume] != nil {
		t.Fatalf("tools emptyDir must not hide tool image's /opt/factory/tools: %v", volumes[toolsVolume])
	}
	cm := volumes[definitionVolume]["configMap"].(map[string]any)
	var hasSetup, hasImages bool
	for _, it := range cm["items"].([]any) {
		path := it.(map[string]any)["path"].(string)
		if path == runtimekit.TeamSetupScript {
			hasSetup = true
		}
		if path == kubekit.ImagesKey {
			hasImages = true
		}
	}
	if !hasSetup || hasImages {
		t.Fatalf("definition items: hasSetup=%v hasImages=%v items=%v", hasSetup, hasImages, cm["items"])
	}

	ws, err := e.Prepare(ctx, sp)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := e.Start(ctx, ws, runtimekit.AgentCmd{Binary: "claude"}); err != nil {
		t.Fatalf("Start: %v", err)
	}
	if idx := shell.find("#op:team-setup"); idx < 0 || !strings.Contains(shell.scripts[idx], common.ContainerToolsRoot) {
		t.Fatalf("expected team setup linking %s, got %q", common.ContainerToolsRoot, shell.scripts)
	}

	// An environment with tools missing from .factory-images.json still asks for factory deploy.
	missing := toolSpecFor(t, "staging")
	if _, err := e.podManifest("pod-2", common.Entry{Spec: missing}, "r2"); err == nil || !strings.Contains(err.Error(), "run factory deploy") {
		t.Fatalf("missing tool image err = %v, want run factory deploy", err)
	}
}
