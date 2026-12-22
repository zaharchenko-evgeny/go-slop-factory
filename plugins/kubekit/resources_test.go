package kubekit

import (
	"reflect"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

func TestContainerResourcesValidate(t *testing.T) {
	valid := []*ContainerResources{
		nil,
		{},
		{Requests: map[string]string{"cpu": "500m", "memory": "2Gi"}, Limits: map[string]string{"cpu": "0.5", "memory": "2048Mi"}},
		{Requests: map[string]string{"cpu": "1", "ephemeral-storage": "10Gi"}},
		{Limits: map[string]string{"nvidia.com/gpu": "1", "memory": "16Gi"}},
	}
	for _, r := range valid {
		if err := r.Validate(); err != nil {
			t.Errorf("%+v: unexpected error: %v", r, err)
		}
	}

	invalid := []struct {
		r    *ContainerResources
		want string
	}{
		{&ContainerResources{Requests: map[string]string{"cpu": "0"}}, "must be positive"},
		{&ContainerResources{Requests: map[string]string{"cpu": "-1"}}, "invalid Kubernetes quantity"},
		{&ContainerResources{Limits: map[string]string{"memory": "4gb"}}, "invalid Kubernetes quantity"},
		{&ContainerResources{Requests: map[string]string{"bad name": "1"}}, "invalid resource name"},
		{&ContainerResources{Requests: map[string]string{"cpu": "2"}, Limits: map[string]string{"cpu": "1500m"}}, "exceeds limit"},
		{&ContainerResources{Requests: map[string]string{"memory": "2Gi"}, Limits: map[string]string{"memory": "1024Mi"}}, "exceeds limit"},
	}
	for _, tc := range invalid {
		err := tc.r.Validate()
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%+v: err = %v, want %q", tc.r, err, tc.want)
		}
	}
}

func TestContainerResourcesOverlay(t *testing.T) {
	base := map[string]any{
		"requests": map[string]any{"cpu": "500m", "nvidia.com/gpu": "1"},
		"limits":   map[string]any{"memory": "2Gi", "nvidia.com/gpu": "1"},
	}
	over := &ContainerResources{
		Requests: map[string]string{"cpu": "4", "memory": "16Gi"},
		Limits:   map[string]string{"cpu": "8", "memory": "16Gi"},
	}
	got := over.Overlay(base)
	want := map[string]any{
		"requests": map[string]any{"cpu": "4", "memory": "16Gi", "nvidia.com/gpu": "1"},
		"limits":   map[string]any{"cpu": "8", "memory": "16Gi", "nvidia.com/gpu": "1"},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("Overlay = %#v, want %#v", got, want)
	}
	// base must not be mutated
	if base["requests"].(map[string]any)["cpu"] != "500m" {
		t.Errorf("base mutated: %#v", base)
	}
}

func TestDecodePodResources(t *testing.T) {
	rp := runtimekit.ResourceProfile{Bindings: map[string]any{
		"air": "xlarge-df",
		"pod": map[string]any{
			"requests": map[string]any{"cpu": "4", "memory": "16Gi"},
			"limits":   map[string]any{"cpu": "8", "memory": "16Gi"},
		},
	}}
	cr, ok, err := DecodePodResources(rp)
	if err != nil || !ok {
		t.Fatalf("DecodePodResources = %v, %v, %v", cr, ok, err)
	}
	if cr.Requests["cpu"] != "4" || cr.Limits["memory"] != "16Gi" {
		t.Errorf("decoded = %+v", cr)
	}

	// Missing pod binding is fine (e.g. Air-only profile)
	if cr, ok, err := DecodePodResources(runtimekit.ResourceProfile{Bindings: map[string]any{"air": "small"}}); err != nil || ok || cr != nil {
		t.Errorf("air-only profile = %v, %v, %v", cr, ok, err)
	}

	// Typo key fails fast
	bad := runtimekit.ResourceProfile{Bindings: map[string]any{
		"pod": map[string]any{"request": map[string]any{"cpu": "1"}},
	}}
	if _, _, err := DecodePodResources(bad); err == nil || !strings.Contains(err.Error(), "unknown key") {
		t.Errorf("typo key err = %v", err)
	}
}
