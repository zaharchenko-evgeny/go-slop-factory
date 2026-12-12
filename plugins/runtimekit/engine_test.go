package runtimekit

import (
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func engineOf(t *testing.T, raw any) (EngineSpec, error) {
	t.Helper()
	return EngineOf(core.FactoryConfig{Config: map[string]any{SectionEngine: raw}})
}

func TestEngineSpecDecodesBothForms(t *testing.T) {
	cases := map[string]struct {
		raw  any
		want EngineSpec
	}{
		"short":               {"0.2.0", EngineSpec{Version: "0.2.0", Repo: DefaultEngineRepo}},
		"object":              {map[string]any{"version": "0.2.0", "repo": "zaharchenko-evgeny/go-slop-factory"}, EngineSpec{Version: "0.2.0", Repo: "zaharchenko-evgeny/go-slop-factory"}},
		"object without repo": {map[string]any{"version": "0.2.0"}, EngineSpec{Version: "0.2.0", Repo: DefaultEngineRepo}},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			got, err := engineOf(t, tc.raw)
			if err != nil {
				t.Fatal(err)
			}
			if got != tc.want {
				t.Fatalf("engine = %+v, want %+v", got, tc.want)
			}
		})
	}
}

func TestEngineSpecRejectsBadValues(t *testing.T) {
	cases := map[string]struct {
		raw  any
		want string
	}{
		"unversioned":          {"latest", "not a release version"},
		"short version":        {"0.2", "not a release version"},
		"empty":                {"", "version is required"},
		"bad repo":             {map[string]any{"version": "0.2.0", "repo": "just-a-name"}, "must be <owner>/<name>"},
		"repo without version": {map[string]any{"repo": "octo/repo"}, "version is required"},
		"repo with host":       {map[string]any{"version": "0.2.0", "repo": "gitlab.com/octo/repo"}, "must be <owner>/<name>"},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			_, err := engineOf(t, tc.raw)
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err = %v, want %q", err, tc.want)
			}
		})
	}
}

func TestEngineSpecImage(t *testing.T) {
	cases := map[string]struct {
		spec EngineSpec
		want string
	}{
		"owner and version": {EngineSpec{Version: "0.2.0", Repo: "Octo/repo"}, "ghcr.io/octo/factory:0.2.0"},
		"github prefix":     {EngineSpec{Version: "0.2.0", Repo: "github.com/Octo/repo"}, "ghcr.io/octo/factory:0.2.0"},
		"default repo":      {EngineSpec{Version: "0.2.0", Repo: DefaultEngineRepo}, "ghcr.io/zaharchenko-evgeny/factory:0.2.0"},
		"no repo":           {EngineSpec{Version: "0.2.0"}, ""},
		"no version":        {EngineSpec{Repo: "octo/repo"}, ""},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := tc.spec.Image(); got != tc.want {
				t.Fatalf("image = %q, want %q", got, tc.want)
			}
		})
	}
}
