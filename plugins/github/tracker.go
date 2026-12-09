// Package github is a tracker backed by GitHub Issues (REST API v3).
//
// Stages are labels "<label_prefix><stage>", fields are "name:value" labels,
// parent/child and blocker links are task-list lines in the issue body.
package github

import (
	"context"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// Tracker implements core.Tracker over GitHub Issues.
type Tracker struct {
	name   string
	cfg    trackerkit.Config
	prefix string
	repo   string
	c      *trackerkit.Client
}

// NewTracker builds a GitHub Issues tracker for cfg.Repo ("owner/name").
func NewTracker(name string, cfg trackerkit.Config) (*Tracker, error) {
	if !strings.Contains(cfg.Repo, "/") {
		return nil, fmt.Errorf("tracker %q: github-issues requires repo as owner/name", name)
	}
	prefix := cfg.LabelPrefix
	if prefix == "" {
		prefix = "stage:"
	}
	c := trackerkit.NewClient(cfg.URL, defaultURL, cfg.TokenEnv)
	c.Accept = "application/vnd.github+json"
	return &Tracker{name: name, cfg: cfg, prefix: prefix, repo: cfg.Repo, c: c}, nil
}

func (t *Tracker) Name() string { return t.name }

type ghLabel struct {
	Name string `json:"name"`
}

type ghIssue struct {
	Number      int       `json:"number"`
	Title       string    `json:"title"`
	Body        string    `json:"body"`
	State       string    `json:"state"`
	HTMLURL     string    `json:"html_url"`
	UpdatedAt   time.Time `json:"updated_at"`
	Labels      []ghLabel `json:"labels"`
	Assignee    *ghUser   `json:"assignee"`
	PullRequest *struct{} `json:"pull_request"`
}

type ghUser struct {
	Login string `json:"login"`
	Type  string `json:"type"`
}

type ghComment struct {
	ID        int64     `json:"id"`
	Body      string    `json:"body"`
	User      ghUser    `json:"user"`
	CreatedAt time.Time `json:"created_at"`
}

func (i ghIssue) labelNames() []string {
	out := make([]string, 0, len(i.Labels))
	for _, l := range i.Labels {
		out = append(out, l.Name)
	}
	return out
}

var (
	slotRe      = regexp.MustCompile(`<!-- factory:slot:(\S+) -->`)
	putMarker   = "<!-- factory:put -->"
	lessonMark  = "<!-- factory:lesson -->"
	childRe     = regexp.MustCompile(`(?m)^- \[( |x|X)\] #(\d+)`)
	blockedByRe = regexp.MustCompile(`(?m)^Blocked by #(\d+)`)
)

func slotMarker(slot string) string { return "<!-- factory:slot:" + slot + " -->" }

func isFactoryBody(b string) bool { return strings.Contains(b, "<!-- factory:") }

func (t *Tracker) path(format string, a ...any) string {
	return "/repos/" + t.repo + fmt.Sprintf(format, a...)
}

// getAll pages through a list endpoint, decoding each page into []T.
func getAll[T any](ctx context.Context, c *trackerkit.Client, path string) ([]T, error) {
	var all []T
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	for page := 1; ; page++ {
		var chunk []T
		if _, err := c.Do(ctx, http.MethodGet, fmt.Sprintf("%s%sper_page=%d&page=%d", path, sep, perPage, page), nil, &chunk); err != nil {
			return nil, err
		}
		all = append(all, chunk...)
		if len(chunk) < perPage {
			return all, nil
		}
	}
}

func (t *Tracker) issue(ctx context.Context, id string) (ghIssue, error) {
	var is ghIssue
	_, err := t.c.Do(ctx, http.MethodGet, t.path("/issues/%s", url.PathEscape(id)), nil, &is)
	return is, err
}

func (t *Tracker) comments(ctx context.Context, id, since string) ([]ghComment, error) {
	p := t.path("/issues/%s/comments", url.PathEscape(id))
	if since != "" {
		p += "?since=" + url.QueryEscape(since)
	}
	return getAll[ghComment](ctx, t.c, p)
}

func (t *Tracker) coreComment(c ghComment) trackerkit.Comment {
	cc := trackerkit.Comment{ID: strconv.FormatInt(c.ID, 10), Author: c.User.Login, Body: c.Body, CreatedAt: c.CreatedAt,
		IsBot: c.User.Type == "Bot" || isFactoryBody(c.Body)}
	if m := slotRe.FindStringSubmatch(c.Body); m != nil {
		cc.Slot = m[1]
	}
	return cc
}

// fieldsFromLabels maps "k:v" labels (other than stage labels) to fields.
func (t *Tracker) fieldsFromLabels(labels []string) map[string]string {
	f := map[string]string{}
	for _, l := range labels {
		if strings.HasPrefix(l, t.prefix) {
			continue
		}
		if k, v, ok := strings.Cut(l, ":"); ok && k != "" {
			f[k] = v
		}
	}
	return f
}

func (t *Tracker) stageOf(labels []string) string {
	for _, l := range labels {
		if strings.HasPrefix(l, t.prefix) {
			return strings.TrimPrefix(l, t.prefix)
		}
	}
	return ""
}

func (t *Tracker) ReadTask(ctx context.Context, ref core.TaskRef) (core.TaskFacts, error) {
	is, err := t.issue(ctx, ref.ID)
	if err != nil {
		return core.TaskFacts{}, err
	}
	cs, err := t.comments(ctx, ref.ID, "")
	if err != nil {
		return core.TaskFacts{}, err
	}
	labels := is.labelNames()
	f := core.TaskFacts{
		ID: ref.ID, Tracker: t.name, Title: is.Title, Stage: t.stageOf(labels),
		Fields: t.fieldsFromLabels(labels), Closed: is.State == "closed", URL: is.HTMLURL,
	}
	info := trackerkit.TaskInfo{Body: is.Body, State: is.State, Labels: labels}
	if is.Assignee != nil {
		info.Assignee = is.Assignee.Login
	}
	for _, c := range cs {
		info.Comments = append(info.Comments, t.coreComment(c))
	}
	info.LastHumanCommentAfterBot = trackerkit.LastHumanAfterBot(info.Comments)
	if info.BlockersClosed, err = t.allClosed(ctx, blockedByRe, is.Body, 1); err != nil {
		trackerkit.SetTaskData(&f, info)
		return f, err
	}
	// Children are checklist lines: "- [x] #N" is closed by hand, otherwise ask GitHub.
	info.ChildrenClosed, err = t.allClosed(ctx, childRe, is.Body, 2)
	trackerkit.SetTaskData(&f, info)
	return f, err
}

// allClosed checks every issue number captured by re (group idx) in body is closed.
func (t *Tracker) allClosed(ctx context.Context, re *regexp.Regexp, body string, idx int) (bool, error) {
	for _, m := range re.FindAllStringSubmatch(body, -1) {
		o, err := t.issue(ctx, m[idx])
		if err != nil {
			return false, err
		}
		if o.State != "closed" {
			return false, nil
		}
	}
	return true, nil
}

func scopeLabels(scope map[string]string) string {
	keys := make([]string, 0, len(scope))
	for k := range scope {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	parts := make([]string, 0, len(keys))
	for _, k := range keys {
		parts = append(parts, k+":"+scope[k])
	}
	return strings.Join(parts, ",")
}

func (t *Tracker) listIssues(ctx context.Context, state string, scope map[string]string, since string) ([]ghIssue, error) {
	q := url.Values{"state": {state}}
	if l := scopeLabels(scope); l != "" {
		q.Set("labels", l)
	}
	if since != "" {
		q.Set("since", since)
	}
	all, err := getAll[ghIssue](ctx, t.c, t.path("/issues?%s", q.Encode()))
	if err != nil {
		return nil, err
	}
	out := all[:0]
	for _, i := range all {
		if i.PullRequest == nil {
			out = append(out, i)
		}
	}
	return out, nil
}

func (t *Tracker) ListActive(ctx context.Context, scope map[string]string) ([]core.TaskRef, error) {
	issues, err := t.listIssues(ctx, "open", scope, "")
	if err != nil {
		return nil, err
	}
	out := make([]core.TaskRef, 0, len(issues))
	for _, i := range issues {
		out = append(out, core.TaskRef{Tracker: t.name, ID: strconv.Itoa(i.Number)})
	}
	return out, nil
}

func (t *Tracker) EnsureStages(ctx context.Context, stages []string) error {
	existing, err := getAll[ghLabel](ctx, t.c, t.path("/labels"))
	if err != nil {
		return err
	}
	have := map[string]bool{}
	for _, l := range existing {
		have[strings.ToLower(l.Name)] = true
	}
	for _, s := range stages {
		name := t.prefix + s
		if have[strings.ToLower(name)] {
			continue
		}
		if err := t.createLabel(ctx, name); err != nil {
			return err
		}
		have[strings.ToLower(name)] = true
	}
	return nil
}

func (t *Tracker) createLabel(ctx context.Context, name string) error {
	_, err := t.c.Do(ctx, http.MethodPost, t.path("/labels"), map[string]string{"name": name, "color": "ededed"}, nil)
	var he *trackerkit.HTTPError
	if errors.As(err, &he) && he.Status == http.StatusUnprocessableEntity {
		return nil // already exists (created concurrently)
	}
	return err
}

func (t *Tracker) Poll(ctx context.Context, scope map[string]string, since time.Time) ([]core.Event, error) {
	sinceStr := since.UTC().Format(time.RFC3339)
	issues, err := t.listIssues(ctx, "all", scope, sinceStr)
	if err != nil {
		return nil, err
	}
	var out []core.Event
	for _, i := range issues {
		if !i.UpdatedAt.After(since) {
			continue
		}
		id := strconv.Itoa(i.Number)
		ref := core.TaskRef{Tracker: t.name, ID: id}
		out = append(out, core.Event{
			Key:  core.EffectKey(core.EventStageChanged, t.name, id, i.UpdatedAt.Format(time.RFC3339Nano)),
			Kind: core.EventStageChanged, Task: ref, At: i.UpdatedAt,
			Data: map[string]any{"stage": t.stageOf(i.labelNames())},
		})
		cs, err := t.comments(ctx, id, sinceStr)
		if err != nil {
			return nil, err
		}
		for _, c := range cs {
			cc := t.coreComment(c)
			if cc.IsBot || !c.CreatedAt.After(since) {
				continue
			}
			out = append(out, core.Event{
				Key:  core.EffectKey(trackerkit.EventHumanComment, t.name, id, cc.ID),
				Kind: trackerkit.EventHumanComment, Task: ref, At: c.CreatedAt,
				Data: map[string]any{"comment_id": cc.ID, "author": cc.Author},
			})
		}
	}
	return out, nil
}

func (t *Tracker) patch(ctx context.Context, id string, body map[string]any) error {
	_, err := t.c.Do(ctx, http.MethodPatch, t.path("/issues/%s", url.PathEscape(id)), body, nil)
	return err
}

func (t *Tracker) postComment(ctx context.Context, id, body string) error {
	_, err := t.c.Do(ctx, http.MethodPost, t.path("/issues/%s/comments", url.PathEscape(id)), map[string]string{"body": body}, nil)
	return err
}

func (t *Tracker) Apply(ctx context.Context, eff core.Effect) error {
	id := eff.Target.ID
	if id == "" {
		return fmt.Errorf("effect %s has no target id", eff.Kind)
	}
	switch eff.Kind {
	case core.EffectStageSet:
		stage := trackerkit.ArgValue(eff)
		if stage == "" {
			return errors.New("stage.set requires a value")
		}
		is, err := t.issue(ctx, id)
		if err != nil {
			return err
		}
		want := t.prefix + stage
		alreadySet := false
		for _, l := range is.labelNames() {
			if l == want {
				alreadySet = true
			} else if strings.HasPrefix(l, t.prefix) {
				if err := t.deleteLabel(ctx, id, l); err != nil {
					return err
				}
			}
		}
		if !alreadySet {
			if err := t.addLabel(ctx, id, want); err != nil {
				return err
			}
		}
		mirrored, ok := t.cfg.StateMirror[stage]
		if (stage == "done" || (ok && t.cfg.DoneState != "" && mirrored == t.cfg.DoneState)) && is.State != "closed" {
			return t.patch(ctx, id, map[string]any{"state": "closed", "state_reason": "completed"})
		}
		return nil
	case trackerkit.EffectLabelSet:
		return t.replaceLabel(ctx, id, trackerkit.ArgValue(eff))
	case trackerkit.EffectLabelUnset:
		return t.deleteLabel(ctx, id, trackerkit.ArgValue(eff))
	case trackerkit.EffectFieldSet:
		fs, err := trackerkit.ResolveField(eff.Args)
		if err != nil {
			return err
		}
		return t.replaceLabelPrefixed(ctx, id, fs.Name+":"+fs.Value, fs.Name+":")
	case trackerkit.EffectCommentPut:
		return t.postComment(ctx, id, trackerkit.Str(eff.Args["body"])+"\n\n"+putMarker)
	case trackerkit.EffectCommentUpsert:
		return t.upsertComment(ctx, id, trackerkit.Str(eff.Args["slot"]), trackerkit.Str(eff.Args["body"]))
	case trackerkit.EffectAssign:
		return t.patch(ctx, id, map[string]any{"assignees": []string{trackerkit.ArgValue(eff)}})
	case trackerkit.EffectIssueCreate:
		return t.createChildren(ctx, id, eff)
	case trackerkit.EffectLessonRecord:
		l, err := trackerkit.LessonFromArgs(eff.Args)
		if err != nil {
			return err
		}
		body := trackerkit.FormatLesson(l) + "\n\n" + lessonMark
		cs, err := t.comments(ctx, id, "")
		if err != nil {
			return err
		}
		for _, c := range cs {
			if c.Body == body {
				return t.replaceLabel(ctx, id, trackerkit.LessonLabel)
			}
		}
		if err := t.postComment(ctx, id, body); err != nil {
			return err
		}
		return t.replaceLabel(ctx, id, trackerkit.LessonLabel)
	case trackerkit.EffectBlockerPark:
		return t.parkBlocker(ctx, id, eff)
	default:
		return fmt.Errorf("tracker %s: unsupported effect %q", t.name, eff.Kind)
	}
}

func (t *Tracker) replaceLabel(ctx context.Context, id, label string) error {
	if label == "" {
		return errors.New("label.set requires a value")
	}
	return t.replaceLabelPrefixed(ctx, id, label, "")
}

func (t *Tracker) deleteLabel(ctx context.Context, id, label string) error {
	_, err := t.c.Do(ctx, http.MethodDelete, t.path("/issues/%s/labels/%s", url.PathEscape(id), url.PathEscape(label)), nil, nil)
	var he *trackerkit.HTTPError
	if errors.As(err, &he) && he.Status == http.StatusNotFound {
		return nil
	}
	return err
}

func (t *Tracker) addLabel(ctx context.Context, id, label string) error {
	if err := t.createLabel(ctx, label); err != nil {
		return err
	}
	_, err := t.c.Do(ctx, http.MethodPost, t.path("/issues/%s/labels", url.PathEscape(id)), map[string]any{"labels": []string{label}}, nil)
	return err
}

// replaceLabelPrefixed sets label, dropping labels that share a configured scoped prefix or extra.
// Uses DELETE + additive POST (never whole-set PUT) so concurrent Air sessions never erase sibling labels.
func (t *Tracker) replaceLabelPrefixed(ctx context.Context, id, label, extra string) error {
	prefixes := append([]string(nil), t.cfg.ScopedPrefix...)
	if extra != "" {
		prefixes = append(prefixes, extra)
	}
	matchedPrefix := ""
	for _, p := range prefixes {
		if p != "" && strings.HasPrefix(label, p) {
			matchedPrefix = p
			break
		}
	}
	if matchedPrefix == "" {
		return t.addLabel(ctx, id, label)
	}
	is, err := t.issue(ctx, id)
	if err != nil {
		return err
	}
	alreadySet := false
	for _, l := range is.labelNames() {
		if l == label {
			alreadySet = true
		} else if strings.HasPrefix(l, matchedPrefix) {
			if err := t.deleteLabel(ctx, id, l); err != nil {
				return err
			}
		}
	}
	if alreadySet {
		return nil
	}
	return t.addLabel(ctx, id, label)
}

func (t *Tracker) upsertComment(ctx context.Context, id, slot, body string) error {
	if slot == "" {
		return errors.New("comment.upsert requires a slot")
	}
	full := body + "\n\n" + slotMarker(slot)
	cs, err := t.comments(ctx, id, "")
	if err != nil {
		return err
	}
	for _, c := range cs {
		if strings.Contains(c.Body, slotMarker(slot)) {
			if c.Body == full {
				return nil
			}
			_, err := t.c.Do(ctx, http.MethodPatch, t.path("/issues/comments/%d", c.ID), map[string]string{"body": full}, nil)
			return err
		}
	}
	return t.postComment(ctx, id, full)
}

func (t *Tracker) createIssue(ctx context.Context, title, body string, labels []string) (int, error) {
	var out ghIssue
	_, err := t.c.Do(ctx, http.MethodPost, t.path("/issues"), map[string]any{"title": title, "body": body, "labels": labels}, &out)
	return out.Number, err
}

// CreateTask opens a standalone issue; stage and fields become labels, as ReadTask reads them back.
func (t *Tracker) CreateTask(ctx context.Context, spec core.NewTaskSpec) (core.TaskRef, error) {
	if spec.Title == "" {
		return core.TaskRef{}, fmt.Errorf("tracker %s: create task requires a title", t.name)
	}
	labels := append([]string(nil), spec.Labels...)
	if spec.Stage != "" {
		labels = append(labels, t.prefix+spec.Stage)
	}
	var fieldLabels []string
	for k, v := range spec.Fields {
		fieldLabels = append(fieldLabels, k+":"+v)
	}
	sort.Strings(fieldLabels)
	n, err := t.createIssue(ctx, spec.Title, spec.Body, append(labels, fieldLabels...))
	if err != nil {
		return core.TaskRef{}, err
	}
	return core.TaskRef{Tracker: t.name, ID: strconv.Itoa(n)}, nil
}

// appendBody adds line to the parent issue body unless present.
func (t *Tracker) appendBody(ctx context.Context, id, line string) error {
	is, err := t.issue(ctx, id)
	if err != nil {
		return err
	}
	if strings.Contains(is.Body, line) {
		return nil
	}
	body := strings.TrimRight(is.Body, "\n")
	if body != "" {
		body += "\n\n"
	}
	return t.patch(ctx, id, map[string]any{"body": body + line})
}

func (t *Tracker) createChildren(ctx context.Context, parent string, eff core.Effect) error {
	specs := trackerkit.ChildSpecs(eff.Args)
	if len(specs) == 0 {
		return errors.New("issue.create requires a title or children")
	}
	pi, err := t.issue(ctx, parent)
	if err != nil {
		return err
	}
	existingTitles := map[string]bool{}
	for _, m := range childRe.FindAllStringSubmatch(pi.Body, -1) {
		if ch, err := t.issue(ctx, m[2]); err == nil && ch.Title != "" {
			existingTitles[ch.Title] = true
		}
	}
	for _, s := range specs {
		if s.Title != "" && existingTitles[s.Title] {
			continue
		}
		labels := append([]string(nil), s.Labels...)
		for k, v := range s.Fields {
			labels = append(labels, k+":"+v)
		}
		for k, v := range t.fieldsFromLabels(pi.labelNames()) { // inherit scope
			if _, ok := s.Fields[k]; !ok {
				labels = append(labels, k+":"+v)
			}
		}
		body := strings.TrimRight(s.Body, "\n") + "\n\nParent: #" + parent
		n, err := t.createIssue(ctx, s.Title, strings.TrimLeft(body, "\n"), labels)
		if err != nil {
			return err
		}
		if s.Title != "" {
			existingTitles[s.Title] = true
		}
		if err := t.appendBody(ctx, parent, fmt.Sprintf("- [ ] #%d", n)); err != nil {
			return err
		}
	}
	return nil
}

func (t *Tracker) parkBlocker(ctx context.Context, parent string, eff core.Effect) error {
	title := trackerkit.Str(eff.Args["title"])
	if title == "" {
		title = "Blocker for #" + parent
	}
	body := trackerkit.Str(eff.Args["body"])
	if body == "" {
		body = trackerkit.Str(eff.Args["reason"])
	}
	pi, err := t.issue(ctx, parent)
	if err != nil {
		return err
	}
	if !blockedByRe.MatchString(pi.Body) || !t.hasBlockerTitled(ctx, pi.Body, title) {
		n, err := t.createIssue(ctx, title, strings.TrimSpace(body+"\n\nBlocks #"+parent), nil)
		if err != nil {
			return err
		}
		if err := t.appendBody(ctx, parent, fmt.Sprintf("Blocked by #%d", n)); err != nil {
			return err
		}
	}
	return t.replaceLabel(ctx, parent, trackerkit.BlockedLabel)
}

func (t *Tracker) hasBlockerTitled(ctx context.Context, body, title string) bool {
	for _, m := range blockedByRe.FindAllStringSubmatch(body, -1) {
		if o, err := t.issue(ctx, m[1]); err == nil && o.Title == title {
			return true
		}
	}
	return false
}
