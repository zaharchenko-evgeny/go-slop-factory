package vcs

import (
	"fmt"
	"net/url"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// EffectPRAssign assigns users to a pull request.
const EffectPRAssign = "pr.assign"

func nonNilStrings(in []string) []string {
	if len(in) == 0 {
		return []string{}
	}
	return in
}

func vcsNeeds(def core.Definition, envName string) []string {
	env, ok := def.Factory.Environments[envName]
	if !ok {
		return nil
	}
	pc := Provider(def.Factory, env.VCS)
	if pc.Adapter == "" && len(pc.Config) == 0 {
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
	return append(prReviewEffectSpecs(), branchMergeEffectSpecs()...)
}

func prReviewEffectSpecs() []core.EffectSpec {
	return []core.EffectSpec{{
		Kind:          EffectPROpen,
		DefaultTarget: "pr",
		Description:   "open a pull request for the task branch",
		Args: map[string]core.ArgSpec{
			"title": {Type: core.ArgString, Description: "pull request title"},
			"body":  {Type: core.ArgString, Description: "pull request body"},
			"draft": {Type: core.ArgBool, Description: "open as draft pull request"},
			"base":  {Type: core.ArgString, Description: "target base branch"},
		},
		NeedsFrom: vcsNeeds,
		Derived: func(eff core.Effect) []core.DerivedEventSpec {
			return []core.DerivedEventSpec{{Kind: EventPRPush}}
		},
	}, {
		Kind:          EffectReviewPut,
		DefaultTarget: "pr",
		Description:   "submit a code review on the pull request",
		Args: map[string]core.ArgSpec{
			"verdict": {Type: core.ArgString, Description: "review verdict (approve, request_changes, comment)"},
			"focus":   {Type: core.ArgString, Description: "review focus label"},
			"body":    {Type: core.ArgString, Description: "review summary text"},
		},
		NeedsFrom:     vcsNeeds,
		ResolveTarget: reviewingNode,
		NaturalKey: func(eff core.Effect, _ core.Facts, _ core.Event) string {
			head := fmt.Sprintf("%v", eff.Expect["head"])
			focus := fmt.Sprintf("%v", eff.Args["focus"])
			return core.EffectKey(eff.Kind, TargetRepo(eff), TargetBranch(eff), head, focus, eff.Target.Attr(attrNode))
		},
		Derived: func(eff core.Effect) []core.DerivedEventSpec {
			data := map[string]any{}
			if v, ok := eff.Args["verdict"]; ok {
				data["verdict"] = v
			}
			if v, ok := eff.Args["focus"]; ok {
				data["focus"] = v
			}
			return []core.DerivedEventSpec{{Kind: EventPRReviewed, Data: data}}
		},
	}, {
		Kind:          EffectPRRequestReviewers,
		DefaultTarget: "pr",
		Description:   "request reviewers on the pull request",
		Args: map[string]core.ArgSpec{
			"reviewers": {Type: core.ArgStringList, Description: "comma-separated reviewer logins"},
		},
		NeedsFrom: vcsNeeds,
	}, {
		Kind:          EffectPRAssign,
		DefaultTarget: "pr",
		Description:   "assign users to the pull request",
		Args: map[string]core.ArgSpec{
			"assignees": {Type: core.ArgStringList, Description: "comma-separated assignee logins"},
		},
		NeedsFrom: vcsNeeds,
	}, {
		Kind:          EffectPRResolveThreads,
		DefaultTarget: "pr",
		Description:   "reply to and resolve pull request review threads",
		Args: map[string]core.ArgSpec{
			"replies": {Type: core.ArgJSON, Description: "JSON array of {thread_id, body} replies to post and resolve"},
		},
		NeedsFrom: vcsNeeds,
	}}
}

func branchMergeEffectSpecs() []core.EffectSpec {
	return []core.EffectSpec{{
		Kind:          EffectPRMirrorStage,
		DefaultTarget: "pr",
		Description:   "mirror the task stage onto the pull request",
		NeedsFrom:     vcsNeeds,
	}, {
		Kind:          EffectBranchUpdate,
		DefaultTarget: "pr",
		Description:   "update the pull request branch from its base branch",
		NeedsFrom:     vcsNeeds,
		NaturalKey: func(eff core.Effect, _ core.Facts, _ core.Event) string {
			head := fmt.Sprintf("%v", eff.Expect["head"])
			return core.EffectKey(eff.Kind, TargetRepo(eff), TargetBranch(eff), head)
		},
		Derived: func(eff core.Effect) []core.DerivedEventSpec {
			return []core.DerivedEventSpec{{Kind: EventPRPush}}
		},
	}, {
		Kind:          EffectMerge,
		DefaultTarget: "pr",
		Description:   "merge the pull request",
		Args: map[string]core.ArgSpec{
			"method": {Type: core.ArgString, Description: "merge method (squash, merge, rebase)"},
			"title":  {Type: core.ArgString, Description: "merge commit title"},
		},
		NeedsFrom: vcsNeeds,
		NaturalKey: func(eff core.Effect, _ core.Facts, _ core.Event) string {
			head := fmt.Sprintf("%v", eff.Expect["head"])
			return core.EffectKey(eff.Kind, TargetRepo(eff), TargetBranch(eff), head)
		},
		Derived: func(eff core.Effect) []core.DerivedEventSpec {
			return []core.DerivedEventSpec{{Kind: EventPRMerged}}
		},
	}}
}
