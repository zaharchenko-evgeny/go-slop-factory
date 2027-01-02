// Package groupkit owns the `groups` section of factory.yaml: who is responsible for a step. A group has
// people, agents or both, and every way to describe a process refers to it by name.
package groupkit

import (
	"errors"
	"fmt"
	"maps"
	"reflect"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

// Section is the factory.yaml key with the groups.
const Section = "groups"

// Access is a rule for people that are not listed by login.
type Access string

const (
	// AccessMember takes everyone with access to the repository or the project.
	AccessMember Access = "member"
	// AccessAnyone takes everyone who can write a comment or a review, also strangers.
	AccessAnyone Access = "anyone"
)

// Group is a list of agents and people, each of whom can act for it.
type Group struct {
	Agents []string `yaml:"agents,omitempty"`
	People *People  `yaml:"people,omitempty"`
}

// People are the members that are not agents.
type People struct {
	Access Access `yaml:"access,omitempty"`
	Logins Logins `yaml:"logins,omitempty"`
	// Question is the comment that asks them where no agent does. {people}, {step} and {answers} are filled in.
	Question string `yaml:"question,omitempty"`
	// State names a process value with a login or a list of logins, so that a step can pick who decides.
	State string `yaml:"state,omitempty"`
}

// Logins is a list of logins, or one list for each tracker and VCS when a person has several logins.
type Logins struct {
	All []string
	By  map[string][]string
}

// UnmarshalYAML reads either form.
func (l *Logins) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind == yaml.MappingNode {
		return value.Decode(&l.By)
	}
	return value.Decode(&l.All)
}

func (l Logins) empty() bool { return len(l.All) == 0 && len(l.By) == 0 }

func (l Logins) has(provider, login string) bool {
	same := func(s string) bool { return login != "" && strings.EqualFold(s, login) }
	return slices.ContainsFunc(l.All, same) || slices.ContainsFunc(l.By[provider], same)
}

// Of reads the groups of a factory.
func Of(fc core.FactoryConfig) (map[string]Group, error) {
	var out map[string]Group
	_, err := fc.Section(Section, &out)
	return out, err
}

// For returns the group as it is on one task, with the people that the process value names.
func (g Group) For(task core.TaskFacts) Group {
	if g.People == nil || g.People.State == "" {
		return g
	}
	values, _ := trackerkit.StateValues(task) // the state facts report the error
	people := *g.People
	people.Logins.All = slices.Concat(people.Logins.All, loginsOf(values[people.State]))
	g.People = &people
	return g
}

// loginsOf reads one login, a list of them, or logins with commas between.
func loginsOf(v any) []string {
	var out []string
	list := trackerkit.StrList(v)
	if s, ok := v.(string); ok {
		list = strings.Split(s, ",")
	}
	for _, login := range list {
		if login = strings.TrimPrefix(strings.TrimSpace(login), "@"); login != "" {
			out = append(out, login)
		}
	}
	return out
}

// HasPerson reports whether the person with this login on a tracker or VCS belongs to the group.
// outsider is what that service says about them.
func (g Group) HasPerson(provider, login string, outsider bool) bool {
	if g.People == nil {
		return false
	}
	return g.People.Access == AccessAnyone || g.People.Access == AccessMember && !outsider || g.People.Logins.has(provider, login)
}

// Heard returns the comments that may reach an agent or count as an answer: those of outsiders only when
// a group takes their author.
func Heard(def core.Definition, task core.TaskFacts) []trackerkit.Comment {
	comments := trackerkit.Comments(task)
	if !slices.ContainsFunc(comments, func(c trackerkit.Comment) bool { return c.Outsider }) {
		return comments
	}
	groups, _ := Of(def.Factory) // Validate reports the error; without groups no outsider is heard
	out := make([]trackerkit.Comment, 0, len(comments))
	for _, c := range comments {
		if c.Outsider && !slices.ContainsFunc(slices.Collect(maps.Values(groups)), func(g Group) bool { return g.For(task).HasPerson(task.Tracker, c.Author, true) }) {
			continue
		}
		out = append(out, c)
	}
	return out
}

func validate(cw *core.CompiledWorkflow, _ *core.Registry, _ string) []error {
	def := cw.Definition
	groups, err := Of(def.Factory)
	if err != nil {
		return []error{err}
	}
	rk := runtimekit.Config(def)
	providers, _ := vcs.Providers(def.Factory) // the vcs domain reports the error
	var errs []error
	for _, name := range slices.Sorted(maps.Keys(groups)) {
		for _, err := range groups[name].check(rk, def.Factory.Trackers, providers) {
			errs = append(errs, fmt.Errorf("group %q: %w", name, err))
		}
	}
	return slices.Concat(errs, checkConditions(cw, groups), checkSteps(cw))
}

func (g Group) check(rk runtimekit.Declared, trackers, providers map[string]core.ProviderConfig) []error {
	var errs []error
	if len(g.Agents) == 0 && g.People == nil {
		errs = append(errs, errors.New("it has neither agents nor people"))
	}
	for _, a := range g.Agents {
		if _, ok := rk.Agents[a]; !ok {
			errs = append(errs, fmt.Errorf("unknown agent %q", a))
		} else if rk.IsHuman(a) {
			errs = append(errs, fmt.Errorf("agent %q is a person: list the login under people", a))
		}
	}
	if g.People == nil {
		return errs
	}
	if g.People.Question != "" && len(g.Agents) > 0 {
		errs = append(errs, errors.New("people.question has no effect, because its agent asks: say in the role of the agent how to ask"))
	}
	switch g.People.Access {
	case AccessMember, AccessAnyone:
	case "":
		if g.People.Logins.empty() && g.People.State == "" {
			errs = append(errs, errors.New("people needs access, logins or state"))
		}
	default:
		errs = append(errs, fmt.Errorf("people.access is %q, it can be %s or %s", g.People.Access, AccessMember, AccessAnyone))
	}
	for _, p := range slices.Sorted(maps.Keys(g.People.Logins.By)) {
		_, isTracker := trackers[p]
		if _, isVCS := providers[p]; !isTracker && !isVCS {
			errs = append(errs, fmt.Errorf("people.logins: unknown tracker or vcs %q", p))
		}
	}
	return errs
}

// Declare adds a group of people that a process describes itself. The same group may be declared again.
func Declare(fc *core.FactoryConfig, name string, people People) error {
	all := map[string]any{}
	if old, ok := fc.Config[Section].(map[string]any); ok {
		all = maps.Clone(old)
	}
	entry := map[string]any{}
	if people.State != "" {
		entry["state"] = people.State
	}
	if len(people.Logins.All) > 0 {
		entry["logins"] = people.Logins.All
	}
	group := map[string]any{"people": entry}
	if old, clash := all[name]; clash {
		if !reflect.DeepEqual(old, group) {
			return fmt.Errorf("factory.yaml has another group %q", name)
		}
		return nil
	}
	all[name] = group
	fc.Config = maps.Clone(fc.Config)
	if fc.Config == nil {
		fc.Config = map[string]any{}
	}
	fc.Config[Section] = all
	return nil
}
