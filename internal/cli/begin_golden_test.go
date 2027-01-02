package cli

import (
	"bytes"
	"flag"
	"os"
	"path/filepath"
	"sort"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

var updateBeginGolden = flag.Bool("update-begin-golden", false, "rewrite the begin JSON goldens")

// beginFixtureFacts matches the prompt fixture of factory/prompt_golden_test.go.
func beginFixtureFacts(env string) core.Facts {
	tf := core.TaskFacts{ID: "42", Tracker: "issues", Title: "Fix login redirect", Stage: "ready",
		URL: "https://github.com/example/repo/issues/42"}
	trackerkit.SetTaskData(&tf, trackerkit.TaskInfo{Body: "Users land on /login after the redirect.", Labels: []string{"bug", "ready"}})
	f := core.Facts{Task: tf, Env: core.EnvFacts{Name: env}}
	vcs.SetPRFacts(&f, &vcs.PRFacts{Number: 7, Repo: "go-slop-factory", Branch: "factory/42-fix-login", Head: "abc123", Base: "main", CI: "green"})
	f.SetNamespace("ask", map[string]any{"notified": true, "question_id": "q-1", "asked_at": "2026-12-09T10:00:00Z",
		"channels": []string{"issues"}, "node": "developer"})
	return f
}

func testRegistry(t *testing.T) *core.Registry {
	t.Helper()
	reg := core.NewRegistry()
	if err := plugins.RegisterAll(reg); err != nil {
		t.Fatal(err)
	}
	return reg
}

// TestBeginReportGolden pins the `factory begin --json` report of every node in the repo factory.
func TestBeginReportGolden(t *testing.T) {
	dir := filepath.Join("..", "..", "factory")
	def, err := plugins.LoadDefinition(testRegistry(t), dir)
	if err != nil {
		t.Fatal(err)
	}
	reg := core.NewRegistry()
	if err := plugins.RegisterAll(reg); err != nil {
		t.Fatal(err)
	}
	cw, err := core.Compile(def, reg)
	if err != nil {
		t.Fatal(err)
	}
	var envs, nodes []string
	for e := range def.Factory.Environments {
		envs = append(envs, e)
	}
	for n := range def.Workflow.Nodes {
		nodes = append(nodes, n)
	}
	sort.Strings(envs)
	sort.Strings(nodes)
	var a App
	for _, env := range envs {
		for _, node := range nodes {
			out, err := a.beginReport(&nodeGate{cw: cw, surface: "local", env: env, node: node, facts: beginFixtureFacts(env), eligible: true})
			if err != nil {
				t.Fatalf("%s/%s: %v", env, node, err)
			}
			var buf bytes.Buffer
			if err := writeJSON(&buf, out); err != nil {
				t.Fatal(err)
			}
			path := filepath.Join("testdata", "begin", env+"--"+node+".json")
			if *updateBeginGolden {
				if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
					t.Fatal(err)
				}
				if err := os.WriteFile(path, buf.Bytes(), 0o644); err != nil {
					t.Fatal(err)
				}
				continue
			}
			want, err := os.ReadFile(path)
			if err != nil {
				t.Fatalf("read golden (run with -update-begin-golden): %v", err)
			}
			if !bytes.Equal(want, buf.Bytes()) {
				t.Errorf("%s differs; run `go test ./internal/cli -run %s -update-begin-golden` if the change is intended", path, t.Name())
			}
		}
	}
}
