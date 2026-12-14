package air

import (
	"reflect"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

func TestNewDecodesEveryConfigKey(t *testing.T) {
	var sc core.SurfaceConfig
	if err := yaml.Unmarshal([]byte(`
type: air
project_id: p1
journal: none
extra: {base_url: "https://air.example", gateway_invoke: true, token_env: MY_TOKEN}
executor: not-read
max_parallel: 3
`), &sc); err != nil {
		t.Fatal(err)
	}
	s, err := New("air", sc, core.NewRegistry())
	if err != nil {
		t.Fatal(err)
	}
	got := s.cfg
	got.SurfaceConfig = core.SurfaceConfig{}
	want := Config{ProjectID: "p1", Extra: map[string]any{"base_url": "https://air.example", "gateway_invoke": true, "token_env": "MY_TOKEN"}}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("cfg = %+v, want %+v", got, want)
	}
	if s.cfg.Type != "air" || s.cfg.Journal != "none" {
		t.Fatalf("type = %q, journal = %q", s.cfg.Type, s.cfg.Journal)
	}
}

func TestMCPConnectorsDecodeTheAirBinding(t *testing.T) {
	var fc core.FactoryConfig
	if err := yaml.Unmarshal([]byte(`
defaults: {mcps: [gh, docs]}
environments: {main: {mcps: [envmcp]}}
agents: {dev: {mcps: [slack]}}
mcps:
  gh: {air: {connector: github}, local: {url: "https://example.com/mcp"}, read_only: true}
  slack: {air: {connector: slack}}
  envmcp: {air: {connector: linear}}
  docs: {local: {command: npx, args: [docs-mcp]}}
`), &fc); err != nil {
		t.Fatal(err)
	}
	if gh := runtimekit.Config(core.Definition{Factory: fc}).MCPs["gh"]; gh.Local == nil || gh.Local.URL != "https://example.com/mcp" || !gh.ReadOnly {
		t.Fatalf("gh = %+v", gh)
	}
	got, err := mcpConnectors(core.Definition{Factory: fc}, "main", "dev")
	if err != nil {
		t.Fatal(err)
	}
	if want := []string{"github", "linear", "slack"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("connectors = %v, want %v", got, want)
	}
	rk := runtimekit.Config(core.Definition{Factory: fc})
	rk.MCPs["slack"] = runtimekit.MCPSpec{Bindings: map[string]any{"air": "slack"}}
	fc = runtimekit.Set(fc, rk)
	if _, err := mcpConnectors(core.Definition{Factory: fc}, "main", "dev"); err == nil {
		t.Fatal("a scalar air binding must fail")
	}
}
