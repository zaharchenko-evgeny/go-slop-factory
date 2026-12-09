package core

import (
	"reflect"
	"strings"
	"testing"
)

type pluginFunc struct {
	name string
	fn   func(r *Registry)
}

func (p pluginFunc) Name() string               { return p.name }
func (p pluginFunc) Register(r *Registry) error { p.fn(r); return nil }

func TestRegisterRejectsConflicts(t *testing.T) {
	tracker := func(string, ProviderConfig) (Tracker, error) { return nil, nil }
	cases := []struct {
		name  string
		first func(r *Registry)
		then  func(r *Registry)
		want  string
	}{
		{
			name:  "duplicate provider",
			first: func(r *Registry) { r.RegisterTracker("t", tracker) },
			then:  func(r *Registry) { r.RegisterTracker("t", tracker) },
			want:  `tracker "t" already registered`,
		},
		{
			name:  "duplicate slot entry",
			first: func(r *Registry) { ProvideSlot(r, "s", "x", 1) },
			then:  func(r *Registry) { ProvideSlot(r, "s", "x", 2) },
			want:  `slot s entry "x" already registered`,
		},
		{
			name:  "effect kind across domains",
			first: func(r *Registry) { r.RegisterDomain(Domain{Name: "a", Effects: []EffectSpec{{Kind: "k"}}}) },
			then:  func(r *Registry) { r.RegisterDomain(Domain{Name: "b", Effects: []EffectSpec{{Kind: "k"}}}) },
			want:  `domain "b": effect kind "k" already registered by domain "a"`,
		},
		{
			name:  "fact namespace across domains",
			first: func(r *Registry) { r.RegisterDomain(Domain{Name: "a", FactNamespaces: []string{"pr"}}) },
			then:  func(r *Registry) { r.RegisterDomain(Domain{Name: "b", FactNamespaces: []string{"pr"}}) },
			want:  `fact namespace "pr" already registered by domain "a"`,
		},
		{
			name:  "duplicate domain",
			first: func(r *Registry) { r.RegisterDomain(Domain{Name: "a"}) },
			then:  func(r *Registry) { r.RegisterDomain(Domain{Name: "a"}) },
			want:  `domain "a" already registered`,
		},
		{
			name:  "empty provider name",
			first: func(*Registry) {},
			then:  func(r *Registry) { r.RegisterEffectHandler("", nil) },
			want:  "effect handler with empty name",
		},
		{
			name:  "empty domain name",
			first: func(*Registry) {},
			then:  func(r *Registry) { r.RegisterDomain(Domain{}) },
			want:  "domain with empty name",
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			r := NewRegistry()
			if err := r.Register(pluginFunc{"first", c.first}); err != nil {
				t.Fatal(err)
			}
			err := r.Register(pluginFunc{"second", c.then})
			if err == nil || !strings.Contains(err.Error(), `register plugin "second"`) || !strings.Contains(err.Error(), c.want) {
				t.Fatalf("err = %v, want plugin %q and %q", err, "second", c.want)
			}
			if got := r.ListPlugins(); !reflect.DeepEqual(got, []string{"first"}) {
				t.Fatalf("plugins = %v, failed plugin must not stay registered", got)
			}
		})
	}
}

func TestRegisterDomainConflictKeepsFirst(t *testing.T) {
	r := NewRegistry()
	_ = r.Register(pluginFunc{"a", func(r *Registry) {
		r.RegisterDomain(Domain{Name: "a", Effects: []EffectSpec{{Kind: "k", DefaultTarget: "a"}}})
	}})
	_ = r.Register(pluginFunc{"b", func(r *Registry) {
		r.RegisterDomain(Domain{Name: "b", Effects: []EffectSpec{{Kind: "k", DefaultTarget: "b"}, {Kind: "other"}}})
	}})
	specs := r.effectSpecs()
	if specs["k"].DefaultTarget != "a" || len(specs) != 1 {
		t.Fatalf("specs = %+v, want only domain a's", specs)
	}
}

func TestDirectConflictPanics(t *testing.T) {
	r := NewRegistry()
	r.RegisterJournal("j", nil)
	defer func() {
		if recover() == nil {
			t.Fatal("conflicting registration outside Register must panic")
		}
	}()
	r.RegisterJournal("j", nil)
}

func TestDomainsIterateInNameOrder(t *testing.T) {
	r := NewRegistry()
	for _, n := range []string{"vcs", "notifications", "trackerkit", "logs"} {
		r.RegisterDomain(Domain{Name: n, Events: []EventSpec{{Kind: n + ".probe", Probed: true}}})
	}
	var names []string
	for _, d := range r.sortedDomains() {
		names = append(names, d.Name)
	}
	if want := []string{"logs", "notifications", "trackerkit", "vcs"}; !reflect.DeepEqual(names, want) {
		t.Fatalf("domains = %v, want %v", names, want)
	}
	cw := &CompiledWorkflow{TargetResolvers: map[string]TargetResolver{}}
	cw.bindEvents(Definition{}, r.sortedDomains())
	want := []string{EventStageChanged, "logs.probe", "notifications.probe", "trackerkit.probe", "vcs.probe", EventScheduleTick}
	if !reflect.DeepEqual(cw.ProbeKinds, want) {
		t.Fatalf("ProbeKinds = %v, want %v", cw.ProbeKinds, want)
	}
}
