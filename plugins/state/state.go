// Package state keeps the variables of a process in the tracker: the state.set effect writes one JSON
// value into a factory comment on the task, and rules read it back as `state.<key>`.
package state

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

const (
	// EffectStateSet writes one state value.
	EffectStateSet = "state.set"

	domain     = "state"
	slotPrefix = "state."
	// maxValue keeps a value with its comment frame under the smallest comment limit of the trackers.
	maxValue = 32 << 10
)

var keyRe = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*$`)

// Plugin registers the state.set effect and the state.* facts.
func Plugin() core.Plugin { return plugin{} }

type plugin struct{}

func (plugin) Name() string { return domain }

func (plugin) Register(r *core.Registry) error {
	r.RegisterDomain(core.Domain{
		Name: domain,
		Effects: []core.EffectSpec{{
			Kind:          EffectStateSet,
			DefaultTarget: "task",
			Description:   "store a JSON value on the task; rules read it as state.<key>",
			Args: map[string]core.ArgSpec{
				"key":   {Type: core.ArgString, Description: "variable name: letters, digits and _"},
				"value": {Type: core.ArgJSON, Description: "any JSON value"},
			},
			NaturalKey: func(eff core.Effect, _ core.Facts, ev core.Event) string {
				return core.EffectKey(eff.Kind, eff.Target.Tracker, eff.Target.ID, trackerkit.Str(eff.Args["key"]), ev.Key)
			},
		}},
		FactNamespaces: []string{domain},
		Validate:       validate,
		Extension: func(*core.CompiledWorkflow, *core.Registry) (core.Extension, error) {
			return core.Extension{Facts: facts{}, Effects: handler{}}, nil
		},
	})
	return nil
}

// validate refuses a state.set whose literal key no rule could read.
func validate(cw *core.CompiledWorkflow, _ *core.Registry, _ string) []error {
	var errs []error
	for _, rule := range cw.Rules {
		for _, eff := range rule.Do {
			key := trackerkit.Str(eff.Args["key"])
			if eff.Kind == EffectStateSet && !strings.HasPrefix(key, "$") && !keyRe.MatchString(key) {
				errs = append(errs, fmt.Errorf("rule %q: state.set: invalid key %q", rule.ID, key))
			}
		}
	}
	return errs
}

type handler struct{}

func (handler) Name() string    { return domain }
func (handler) Kinds() []string { return []string{EffectStateSet} }

// Apply writes each key into a comment of its own, so parallel runs that set different keys do not
// overwrite each other.
func (handler) Apply(ctx context.Context, eff core.Effect) error {
	disp := core.EffectDispatcherFrom(ctx)
	if disp == nil {
		return errors.New("state.set needs an engine")
	}
	key := trackerkit.Str(eff.Args["key"])
	if !keyRe.MatchString(key) {
		return fmt.Errorf("state.set: invalid key %q", key)
	}
	body, err := format(key, eff.Args["value"])
	if err != nil {
		return err
	}
	return disp.DispatchEffect(ctx, core.Effect{
		Key:    eff.Key + "|comment",
		Kind:   trackerkit.EffectCommentUpsert,
		Target: eff.Target,
		Args:   map[string]any{"slot": slotPrefix + key, "body": body},
	})
}

func header(key string) string { return "**State** `" + key + "`\n\n```json\n" }

const footer = "\n```"

// format renders value as a readable comment. The JSON encoder escapes < and newlines, so a value can
// neither close the code block nor carry a factory marker.
func format(key string, value any) (string, error) {
	raw, err := json.MarshalIndent(value, "", "  ")
	if err != nil {
		return "", fmt.Errorf("state.set %s: %w", key, err)
	}
	if len(raw) > maxValue {
		return "", fmt.Errorf("state.set %s: value is %d bytes, the limit is %d: store a link instead", key, len(raw), maxValue)
	}
	return header(key) + string(raw) + footer, nil
}

// parse reads the value back. ok is false for a comment that is not a state comment for key.
func parse(key, body string) (value any, ok bool, err error) {
	rest, ok := strings.CutPrefix(strings.ReplaceAll(body, "\r\n", "\n"), header(key))
	if !ok {
		return nil, false, nil
	}
	raw, _, ok := strings.Cut(rest, footer)
	if !ok {
		return nil, false, nil
	}
	if err := json.Unmarshal([]byte(raw), &value); err != nil {
		return nil, true, fmt.Errorf("state comment for %s does not hold valid JSON: %w", key, err)
	}
	return value, true, nil
}

// facts exposes the state comments of the task as the `state` map.
type facts struct{}

func (facts) Name() string      { return domain }
func (facts) Namespace() string { return domain }

// Read trusts only comments the factory, or someone who may change the task, wrote: on a shared
// tracker anyone can post a comment that looks like state.
func (facts) Read(_ context.Context, _ string, _ core.EnvironmentSpec, _ core.TaskRef, current core.Facts) (any, error) {
	out := map[string]any{}
	for _, c := range trackerkit.Comments(current.Task) {
		key, ok := strings.CutPrefix(c.Slot, slotPrefix)
		if !ok || !c.Trusted {
			continue
		}
		value, ok, err := parse(key, c.Body)
		if err != nil {
			return nil, err
		}
		if ok {
			out[key] = value
		}
	}
	return out, nil
}
