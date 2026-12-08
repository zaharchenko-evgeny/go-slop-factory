package air

import (
	"reflect"
	"testing"

	"gopkg.in/yaml.v3"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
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
