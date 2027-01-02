package trackerkit

import (
	"fmt"
	"net/url"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// EnvTracker returns the tracker name envName uses: its own, or the only one the factory has.
func EnvTracker(def core.Definition, envName string) string {
	name := def.Factory.Environments[envName].Tracker
	if name == "" && len(def.Factory.Trackers) == 1 {
		for k := range def.Factory.Trackers {
			name = k
		}
	}
	return name
}

// EnvTrackerAdapter returns the tracker adapter name used by envName.
func EnvTrackerAdapter(def core.Definition, envName string) string {
	return def.Factory.Trackers[EnvTracker(def, envName)].Adapter
}

// CommentBody returns the comment text of a comment effect: a mapping entry fills body, a scalar
// effect entry lands in value.
func CommentBody(eff core.Effect) string {
	if body := Str(eff.Args["body"]); body != "" {
		return body
	}
	return Str(eff.Args["value"])
}

// ApplyTarget validates the target and the comment body of a tracker effect and returns the
// target id, so every adapter refuses an empty comment body the same way.
func ApplyTarget(eff core.Effect) (string, error) {
	if eff.Target.ID == "" {
		return "", fmt.Errorf("effect %s has no target id", eff.Kind)
	}
	if err := ValidateCommentBody(eff); err != nil {
		return "", err
	}
	return eff.Target.ID, nil
}

// ValidateCommentBody refuses a comment effect whose body resolves to nothing. A verdict with
// no reason must fail at the effect instead of posting a marker-only comment.
func ValidateCommentBody(eff core.Effect) error {
	switch eff.Kind {
	case EffectCommentPut, EffectCommentUpsert:
		if CommentBody(eff) == "" {
			return fmt.Errorf("%s: body is empty", eff.Kind)
		}
	}
	return nil
}

// PollEventKinds returns the standard event kinds emitted by tracker Poll implementations.
func PollEventKinds() []string {
	return []string{core.EventStageChanged, EventHumanComment}
}

func trackerNeeds(def core.Definition, envName string) []string {
	env, ok := def.Factory.Environments[envName]
	if !ok {
		return nil
	}
	pc, ok := def.Factory.Trackers[env.Tracker]
	if !ok {
		return nil
	}
	cfg, err := ParseConfig(pc)
	if err != nil {
		return nil
	}
	var out []string
	if cfg.TokenEnv != "" {
		out = append(out, "secret:"+cfg.TokenEnv)
	}
	if cfg.URL != "" {
		if u, err := url.Parse(cfg.URL); err == nil && u.Hostname() != "" {
			out = append(out, "egress:"+u.Hostname())
		}
	}
	return out
}

func effectSpecs() []core.EffectSpec {
	return append(append(labelCommentEffectSpecs(), taskActionEffectSpecs()...), taskCreateSpec())
}

func labelCommentEffectSpecs() []core.EffectSpec {
	labelKey := func(eff core.Effect, _ core.Facts, _ core.Event) string {
		return core.EffectKey(eff.Kind, eff.Target.Kind, eff.Target.Tracker, eff.Target.Attr("repo"), eff.Target.ID, ArgValue(eff))
	}
	return []core.EffectSpec{{
		Kind:          EffectLabelSet,
		DefaultTarget: "task",
		Description:   "add a label to the task",
		Args:          map[string]core.ArgSpec{"value": {Type: core.ArgString, Description: "label name to add"}},
		NeedsFrom:     trackerNeeds,
		NaturalKey:    labelKey,
		Derived: func(eff core.Effect) []core.DerivedEventSpec {
			val := fmt.Sprint(eff.Args["value"])
			return []core.DerivedEventSpec{{
				Kind:     EventLabelAdded,
				DedupKey: EventLabelAdded + ":" + val,
				Data:     map[string]any{"label": eff.Args["value"]},
			}}
		},
	}, {
		Kind:          EffectLabelUnset,
		DefaultTarget: "task",
		Description:   "remove a label from the task",
		Args:          map[string]core.ArgSpec{"value": {Type: core.ArgString, Description: "label name to remove"}},
		NeedsFrom:     trackerNeeds,
		NaturalKey:    labelKey,
	}, {
		Kind:          EffectCommentUpsert,
		DefaultTarget: "task",
		Description:   "update or create a slotted comment on the task",
		Args: map[string]core.ArgSpec{
			"slot": {Type: core.ArgString, Description: "stable slot key to update or create"},
			"body": {Type: core.ArgString, Description: "comment text"},
		},
		NeedsFrom: trackerNeeds,
		NaturalKey: func(eff core.Effect, _ core.Facts, _ core.Event) string {
			slot := fmt.Sprintf("%v", eff.Args["slot"])
			return core.EffectKey(eff.Kind, eff.Target.Kind, eff.Target.Tracker, eff.Target.ID, slot)
		},
	}, {
		Kind:          EffectCommentPut,
		DefaultTarget: "task",
		Description:   "post a comment on the task",
		Args: map[string]core.ArgSpec{
			"body":  {Type: core.ArgString, Description: "comment text"},
			"slot":  {Type: core.ArgString, Description: "optional slot tag"},
			"value": {Type: core.ArgString, Description: "comment text"},
		},
		NeedsFrom: trackerNeeds,
	}}
}

func taskActionEffectSpecs() []core.EffectSpec {
	return []core.EffectSpec{{
		Kind:          EffectFieldSet,
		DefaultTarget: "task",
		Description:   "set a custom field on the task",
		Args: map[string]core.ArgSpec{
			"name":  {Type: core.ArgString, Description: "custom field name"},
			"field": {Type: core.ArgString, Description: "custom field name"},
			"value": {Type: core.ArgString, Description: "field value"},
			"from":  {Type: core.ArgInt, Description: "numeric value mapped through sizes"},
			"sizes": {Type: core.ArgJSON, Description: "bucket name to upper-bound map"},
		},
		NeedsFrom: trackerNeeds,
	}, {
		Kind:          EffectAssign,
		DefaultTarget: "task",
		Description:   "assign the task to a user",
		Args:          map[string]core.ArgSpec{"value": {Type: core.ArgString, Description: "assignee login"}},
		NeedsFrom:     trackerNeeds,
	}, {
		Kind:          EffectIssueCreate,
		DefaultTarget: "task",
		Description:   "create one or more child issues linked to the task",
		Args: map[string]core.ArgSpec{
			"children": {Type: core.ArgJSON, Description: "JSON array of child issues in delivery order ({title, body, labels, fields, after}); after lists the titles of earlier ones that must be done first"},
			"stage":    {Type: core.ArgString, Description: "stage the child issues start in; without one they wait for a person"},
			"title":    {Type: core.ArgString, Description: "child issue title"},
			"body":     {Type: core.ArgString, Description: "child issue body"},
			"repo":     {Type: core.ArgString, Description: "target repository"},
			"labels":   {Type: core.ArgStringList, Description: "comma-separated labels"},
			"fields":   {Type: core.ArgJSON, Description: "custom fields map"},
		},
		NeedsFrom: trackerNeeds,
	}, {
		Kind:          EffectLessonRecord,
		DefaultTarget: "task",
		Description:   "record a lesson learned on the task",
		Args: map[string]core.ArgSpec{
			"lessons":  {Type: core.ArgJSON, Description: "list of lessons ({scope, target, text, evidence})"},
			"lesson":   {Type: core.ArgJSON, Description: "single lesson object"},
			"scope":    {Type: core.ArgString, Description: "lesson scope (project, factory, engine)"},
			"target":   {Type: core.ArgString, Description: "lesson target"},
			"text":     {Type: core.ArgString, Description: "lesson text"},
			"evidence": {Type: core.ArgString, Description: "supporting evidence"},
		},
		NeedsFrom: trackerNeeds,
	}, {
		Kind:          EffectBlockerPark,
		DefaultTarget: "task",
		Description:   "park a blocking issue linked to the task",
		Args: map[string]core.ArgSpec{
			"title":  {Type: core.ArgString, Description: "short blocker title"},
			"reason": {Type: core.ArgString, Description: "why the task is blocked"},
			"body":   {Type: core.ArgString, Description: "detailed blocker description"},
		},
		NeedsFrom: trackerNeeds,
	}}
}
