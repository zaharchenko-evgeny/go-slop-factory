package kubernetes

import (
	"strings"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func block(kv map[string]any) core.SurfaceConfig {
	return core.SurfaceConfig{Type: Type, Config: kv}
}

func TestDecodeConfigDefaults(t *testing.T) {
	c, rt, err := decodeConfig("cluster", block(map[string]any{"image": "f:1", "executor": "agents"}))
	if err != nil {
		t.Fatal(err)
	}
	if c.Namespace != "default" || c.Storage.Size != "1Gi" || c.grace != 10*time.Minute || c.Webhooks.Service {
		t.Fatalf("defaults = %+v", c)
	}
	if rt.Executor != "agents" {
		t.Fatalf("runtime config not decoded: %+v", rt)
	}
}

func TestDecodeConfigWebhooksSetListenAddr(t *testing.T) {
	_, rt, err := decodeConfig("c", block(map[string]any{"image": "f:1", "executor": "a", "webhooks": map[string]any{"ingress": map[string]any{"host": "f.example.com"}}}))
	if err != nil {
		t.Fatal(err)
	}
	if rt.Extra["listen_addr"] != "0.0.0.0:8080" {
		t.Fatalf("extra = %v", rt.Extra)
	}
	c, rt, err := decodeConfig("c", block(map[string]any{"image": "f:1", "executor": "a", "webhooks": map[string]any{"service": true}, "extra": map[string]any{"listen_addr": ":9000", "k": "v"}}))
	if err != nil || rt.Extra["listen_addr"] != ":9000" || rt.Extra["k"] != "v" || !c.Webhooks.Service {
		t.Fatalf("explicit listen_addr must win: %v %+v", err, rt.Extra)
	}
}

func TestOrchestratorImage(t *testing.T) {
	withEngine := func(version, repo string) core.Definition {
		spec := map[string]any{"version": version}
		if repo != "" {
			spec["repo"] = repo
		}
		return core.Definition{Factory: core.FactoryConfig{Config: map[string]any{"engine": spec}}}
	}
	cases := map[string]struct {
		cfg  Config
		def  core.Definition
		want string
		err  string
	}{
		"configured image":   {cfg: Config{Image: "ghcr.io/acme/factory:v1"}, want: "ghcr.io/acme/factory:v1"},
		"engine default":     {def: withEngine("0.2.0", "octo/repo"), want: "ghcr.io/octo/factory:0.2.0"},
		"no image or engine": {err: "image is required"},
		"engine without repo": {def: withEngine("0.2.0", ""),
			want: "ghcr.io/zaharchenko-evgeny/factory:0.2.0"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			s := &Surface{name: "cluster", cfg: tc.cfg}
			got, err := s.orchestratorImage(tc.def)
			if tc.err != "" {
				if err == nil || !strings.Contains(err.Error(), tc.err) {
					t.Fatalf("err = %v, want %q", err, tc.err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("image = %q, %v, want %q", got, err, tc.want)
			}
		})
	}
}

func TestDecodeConfigRejects(t *testing.T) {
	ok := func(kv map[string]any) map[string]any {
		m := map[string]any{"image": "f:1", "executor": "agents"}
		for k, v := range kv {
			m[k] = v
		}
		return m
	}
	cases := map[string]struct {
		kv   map[string]any
		want string
	}{
		"no executor":     {map[string]any{"image": "f:1"}, "executor is required"},
		"bad image":       {ok(map[string]any{"image": "f 1"}), "invalid image"},
		"unknown key":     {ok(map[string]any{"namspace": "x"}), `unknown key "namspace"`},
		"worktree_root":   {ok(map[string]any{"worktree_root": "/x"}), "unknown key"},
		"bad namespace":   {ok(map[string]any{"namespace": "Bad_NS"}), "namespace"},
		"bad size":        {ok(map[string]any{"storage": map[string]any{"size": "ten"}}), "storage.size"},
		"bad grace":       {ok(map[string]any{"grace_period": "soon"}), "grace_period"},
		"negative grace":  {ok(map[string]any{"grace_period": "-1s"}), "grace_period"},
		"bad secret":      {ok(map[string]any{"env_from": []any{"Bad Secret"}}), "env_from"},
		"manifests abs":   {ok(map[string]any{"manifests": []any{"/etc"}}), "manifests"},
		"manifests up":    {ok(map[string]any{"manifests": []any{"../x"}}), "manifests"},
		"bad host":        {ok(map[string]any{"webhooks": map[string]any{"ingress": map[string]any{"host": "a b"}}}), "host"},
		"bad listen_addr": {ok(map[string]any{"webhooks": map[string]any{"service": true}, "extra": map[string]any{"listen_addr": "nope"}}), "listen_addr"},
		"bad resources":   {ok(map[string]any{"resources": map[string]any{"requests": map[string]any{"cpu": "2"}, "limits": map[string]any{"cpu": "1"}}}), "exceeds limit"},
		"bad poll":        {ok(map[string]any{"poll_interval": "0s"}), ""}, // validated by the runtime kit in New
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, _, err := decodeConfig("cluster", block(tc.kv))
			if tc.want == "" {
				return
			}
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}
