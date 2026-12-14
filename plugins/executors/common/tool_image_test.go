package common

import (
	"context"
	"errors"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

type fakeDocker struct {
	mu     sync.Mutex
	calls  [][]string
	images map[string]bool
	fail   error
	onCall func(args []string)
}

func newFakeDocker() *fakeDocker { return &fakeDocker{images: map[string]bool{}} }

func (f *fakeDocker) run(_ context.Context, args ...string) (string, error) {
	f.mu.Lock()
	f.calls = append(f.calls, append([]string(nil), args...))
	onCall, fail := f.onCall, f.fail
	f.mu.Unlock()
	if onCall != nil {
		onCall(args)
	}
	if fail != nil {
		return "", fail
	}
	if len(args) >= 2 && args[0] == "build" {
		f.mu.Lock()
		f.images[args[2]] = true
		f.mu.Unlock()
	}
	if len(args) >= 2 && args[0] == "image" && args[1] == "inspect" {
		f.mu.Lock()
		ok := f.images[args[len(args)-1]]
		f.mu.Unlock()
		if !ok {
			return "", errors.New("no such image")
		}
	}
	return "", nil
}

func (f *fakeDocker) builds() int {
	f.mu.Lock()
	defer f.mu.Unlock()
	n := 0
	for _, c := range f.calls {
		if c[0] == "build" {
			n++
		}
	}
	return n
}

func toolImageFixture(t *testing.T, script bool) ToolImageSpec {
	t.Helper()
	def := t.TempDir()
	if err := os.WriteFile(filepath.Join(def, "factory.yaml"), []byte("name: demo\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.MkdirAll(filepath.Join(def, ".git", "objects"), 0o755); err != nil {
		t.Fatal(err)
	}
	engine := filepath.Join(t.TempDir(), "factory")
	if err := os.WriteFile(engine, []byte("ELF"), 0o755); err != nil {
		t.Fatal(err)
	}
	tool := runtimekit.Tool{Name: "uv", Spec: runtimekit.ToolSpec{Config: map[string]any{"uv": []any{"ruff==0.1"}}}, Dir: def}
	if script {
		tool = runtimekit.Tool{Name: "login", Spec: runtimekit.ToolSpec{Script: "login.sh"}, Dir: def}
	}
	return ToolImageSpec{
		Factory: "demo", Env: "app", Base: "base:1", Tools: []runtimekit.Tool{tool},
		Engine: engine, DefinitionDir: def,
	}
}

// captureContext records the build context the builder hands to `docker build`.
func captureContext(t *testing.T) (*fakeDocker, *[]string, *string, *map[string]string) {
	t.Helper()
	f := newFakeDocker()
	var files []string
	contents := map[string]string{}
	df := ""
	f.onCall = func(args []string) {
		if len(args) == 0 || args[0] != "build" {
			return
		}
		ctxDir := args[len(args)-1]
		files = nil
		err := filepath.WalkDir(ctxDir, func(p string, d os.DirEntry, err error) error {
			if err != nil || d.IsDir() {
				return err
			}
			rel, _ := filepath.Rel(ctxDir, p)
			files = append(files, filepath.ToSlash(rel))
			return nil
		})
		if err != nil {
			t.Errorf("walk build context: %v", err)
		}
		sort.Strings(files)
		for _, rel := range files {
			raw, err := os.ReadFile(filepath.Join(ctxDir, rel))
			if err != nil {
				t.Errorf("read build context file %s: %v", rel, err)
				continue
			}
			contents[rel] = string(raw)
		}
		raw, err := os.ReadFile(filepath.Join(ctxDir, "Dockerfile"))
		if err != nil {
			t.Errorf("read generated Dockerfile: %v", err)
			return
		}
		df = string(raw)
	}
	return f, &files, &df, &contents
}

func TestToolImageDockerfileIsGolden(t *testing.T) {
	want := `FROM base:1
RUN --mount=type=bind,source=factory,target=/opt/factory/bin/factory --mount=type=bind,source=definition,target=/run/factory/definition \
    /opt/factory/bin/factory -C /run/factory/definition setup --env 'app' --root /opt/factory/tools && chmod -R a+rwX /opt/factory/tools
`
	f, files, df, _ := captureContext(t)
	spec := toolImageFixture(t, false)
	tag, err := NewToolImageBuilder(f.run).Build(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	if tag != ToolImageTag(spec) {
		t.Fatalf("tag = %q, want %q", tag, ToolImageTag(spec))
	}
	if *df != want {
		t.Fatalf("Dockerfile =\n%s\nwant\n%s", *df, want)
	}
	wantFiles := []string{"Dockerfile", "definition/factory.yaml", "factory"}
	if strings.Join(*files, ",") != strings.Join(wantFiles, ",") {
		t.Fatalf("build context holds %v, want %v", *files, wantFiles)
	}
	// the engine binary reaches the setup step as a bind mount, so no layer of the image holds it
	for _, forbidden := range []string{"COPY", "ADD", "rm -rf"} {
		if strings.Contains(*df, forbidden) {
			t.Fatalf("Dockerfile keeps the engine binary in a layer (%q):\n%s", forbidden, *df)
		}
	}
	if !strings.Contains(*df, "--mount=type=bind,source=factory,target="+EngineBinPath) {
		t.Fatalf("Dockerfile does not bind-mount the engine binary:\n%s", *df)
	}
}

func TestToolImageTagIsStableAndMovesWithEveryInput(t *testing.T) {
	spec := toolImageFixture(t, false)
	base := ToolImageTag(spec)
	if base == "" || base != ToolImageTag(spec) {
		t.Fatalf("tag %q is not stable", base)
	}
	if !strings.HasPrefix(base, "factory-demo-app:") {
		t.Fatalf("tag %q does not name the factory and environment", base)
	}

	spec.Base = "base:2"
	if ToolImageTag(spec) == base {
		t.Error("a changed base image kept the tag")
	}
	spec = toolImageFixture(t, false)
	spec.Tools[0].Spec.Config = map[string]any{"uv": []any{"ruff==0.2"}}
	if ToolImageTag(spec) == base {
		t.Error("a changed tool spec kept the tag")
	}
	spec = toolImageFixture(t, true)
	if err := os.WriteFile(filepath.Join(spec.DefinitionDir, "login.sh"), []byte("npm i -g x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	first := ToolImageTag(spec)
	if err := os.WriteFile(filepath.Join(spec.DefinitionDir, "login.sh"), []byte("npm i -g y\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if ToolImageTag(spec) == first {
		t.Error("a changed tool script kept the tag")
	}
	if ToolImageTag(ToolImageSpec{Factory: "demo", Env: "app"}) != "" {
		t.Error("an environment without tools got a tag")
	}
}

func TestToolImageBuildSecretsStayOutOfTheContextAndTag(t *testing.T) {
	f, _, df, contents := captureContext(t)
	spec := toolImageFixture(t, true)
	if err := os.WriteFile(filepath.Join(spec.DefinitionDir, "login.sh"), []byte("npm i -g x\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	spec.Secrets = map[string]string{"GH_TOKEN": "s3cr3t-value"}
	tag, err := NewToolImageBuilder(f.run).Build(context.Background(), spec)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(tag, "s3cr3t-value") {
		t.Fatalf("tag %q holds a secret value", tag)
	}
	if !strings.Contains(*df, "--mount=type=secret,id=GH_TOKEN") {
		t.Fatalf("Dockerfile does not mount the secret:\n%s", *df)
	}
	if !strings.Contains(*df, `export GH_TOKEN="$(cat /run/secrets/GH_TOKEN)"; `) {
		t.Fatalf("Dockerfile does not export the secret into the setup step:\n%s", *df)
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	var secretSrc, buildCtx string
	for _, c := range f.calls {
		if c[0] != "build" {
			continue
		}
		buildCtx = c[len(c)-1]
		for i, a := range c {
			if a == "--secret" {
				secretSrc = strings.TrimPrefix(c[i+1], "id=GH_TOKEN,src=")
			}
		}
	}
	if secretSrc == "" {
		t.Fatalf("docker build argv carries no secret: %v", f.calls)
	}
	if strings.HasPrefix(secretSrc, buildCtx+string(os.PathSeparator)) {
		t.Fatalf("secret %q sits inside the build context %q", secretSrc, buildCtx)
	}
	for rel, raw := range *contents {
		if strings.Contains(raw, "s3cr3t-value") {
			t.Fatalf("build context file %q holds the secret value", rel)
		}
	}
}

func TestToolImageBuildsOncePerTagAndReusesADaemonTag(t *testing.T) {
	f := newFakeDocker()
	spec := toolImageFixture(t, false)
	b := NewToolImageBuilder(f.run)
	for i := 0; i < 3; i++ {
		if _, err := b.Build(context.Background(), spec); err != nil {
			t.Fatal(err)
		}
	}
	if f.builds() != 1 {
		t.Fatalf("builds = %d, want 1", f.builds())
	}

	// a new process finds the tag in the daemon and builds nothing
	next := newFakeDocker()
	next.images[ToolImageTag(spec)] = true
	if _, err := NewToolImageBuilder(next.run).Build(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	if next.builds() != 0 {
		t.Fatalf("builds = %d, want 0 for an existing tag", next.builds())
	}
}

func TestToolImageBuildsOnceUnderConcurrentBuilds(t *testing.T) {
	f := newFakeDocker()
	spec := toolImageFixture(t, false)
	b := NewToolImageBuilder(f.run)
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_, errs[i] = b.Build(context.Background(), spec)
		}()
	}
	wg.Wait()
	for _, err := range errs {
		if err != nil {
			t.Fatal(err)
		}
	}
	if f.builds() != 1 {
		t.Fatalf("concurrent builds = %d, want 1", f.builds())
	}
}

func TestToolImageBuildFailsWithoutAnEngineBinary(t *testing.T) {
	f := newFakeDocker()
	spec := toolImageFixture(t, false)
	spec.Engine = ""
	_, err := NewToolImageBuilder(f.run).Build(context.Background(), spec)
	if err == nil || !strings.Contains(err.Error(), "FACTORY_LINUX_BIN") {
		t.Fatalf("err = %v", err)
	}
}

func TestToolImageDockerfileInstallsExactlyTheSpecTools(t *testing.T) {
	def := core.Definition{
		Factory: runtimekit.Set(core.FactoryConfig{
			Environments: map[string]core.EnvironmentSpec{"app": {Tools: []string{"envtool"}}},
		}, runtimekit.Declared{
			Tools:  map[string]runtimekit.ToolSpec{"envtool": {}, "agenttool": {}},
			Roles:  map[string]runtimekit.RoleSpec{"dev": {}},
			Agents: map[string]runtimekit.AgentSpec{"dev": {Role: "dev", Tools: []string{"agenttool"}}},
		}),
		Workflow: core.WorkflowConfig{Nodes: map[string]core.NodeSpec{"implement": {Agent: "dev"}}},
	}
	spec := toolImageFixture(t, false)
	spec.Tools = runtimekit.EnvTools(def, spec.Env)
	f, _, df, _ := captureContext(t)
	if _, err := NewToolImageBuilder(f.run).Build(context.Background(), spec); err != nil {
		t.Fatal(err)
	}
	// `setup` without --agent installs the environment union, so that union must be spec.Tools;
	// a scoped setup step would bake less than the tag and the build secrets cover
	for _, flag := range []string{"--role", "--agent"} {
		if strings.Contains(*df, flag) {
			t.Fatalf("the Dockerfile scopes the setup step (%s):\n%s", flag, *df)
		}
	}
	names := func(tools []runtimekit.Tool) string {
		var out []string
		for _, tl := range tools {
			out = append(out, tl.Name)
		}
		return strings.Join(out, ",")
	}
	if installed, baked := names(runtimekit.EnvTools(def, spec.Env)), names(spec.Tools); installed != baked {
		t.Fatalf("the Dockerfile installs %s, spec.Tools is %s", installed, baked)
	}
	if !strings.Contains(names(spec.Tools), "agenttool") {
		t.Fatalf("spec.Tools = %s, want the agent's tool", names(spec.Tools))
	}
}

func TestEnvToolImageSpecTakesTheSecretsOnlyForAScriptTool(t *testing.T) {
	def := toolImageFixture(t, false)
	spec := runtimekit.WorkspaceSpec{
		FactoryName: "demo", EnvironmentName: "app", DefinitionDir: def.DefinitionDir,
		EngineBinary: def.Engine, Tools: def.Tools,
	}
	cfg := Config{Secrets: map[string]string{"GH_TOKEN": "TEST_GH_TOKEN"}}
	got := EnvToolImageSpec(spec, "base:1", cfg, func(string) string { return "v" })
	if len(got.Secrets) != 0 {
		t.Fatalf("a package tool got build secrets: %v", got.Secrets)
	}
	spec.Tools = toolImageFixture(t, true).Tools
	got = EnvToolImageSpec(spec, "base:1", cfg, func(string) string { return "v" })
	if got.Secrets["GH_TOKEN"] != "v" {
		t.Fatalf("a script tool got secrets %v", got.Secrets)
	}
}

func TestBuildContextHashMovesWithTheContext(t *testing.T) {
	dir := t.TempDir()
	df := filepath.Join(dir, "Dockerfile")
	if err := os.WriteFile(df, []byte("FROM base\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	first, err := BuildContextHash(df)
	if err != nil {
		t.Fatal(err)
	}
	again, err := BuildContextHash(df)
	if err != nil || again != first {
		t.Fatalf("hash is not stable: %q %q err=%v", first, again, err)
	}
	if err := os.WriteFile(filepath.Join(dir, "script.sh"), []byte("echo hi\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	if moved, err := BuildContextHash(df); err != nil || moved == first {
		t.Fatalf("hash did not move with a new context file: %q err=%v", moved, err)
	}
}
