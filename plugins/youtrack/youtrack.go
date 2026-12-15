// Package youtrack is a tracker backed by the YouTrack REST API.
//
// Stages are tags "<label_prefix><stage>", labels are tags, other fields are
// custom fields. state_mirror drives the native State field.
package youtrack

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"net/url"
	"regexp"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

const (
	adapter  = "youtrack"
	pageSize = 100
	slotFmt  = "<!-- factory:slot:%s -->"
	putMark  = "<!-- factory:put -->"
	issueFld = "idReadable,summary,description,resolved,updated," +
		"customFields($type,name,value($type,name,login,text,presentation))," +
		"tags(id,name),comments(id,text,created,author(login))," +
		"links(direction,linkType(name),issues(idReadable,summary,resolved))"
)

var slotRe = regexp.MustCompile(`<!-- factory:slot:(\S+) -->`)

// Tracker implements core.Tracker over YouTrack.
type Tracker struct {
	name     string
	cfg      trackerkit.Config
	prefix   string
	c        *trackerkit.Client
	botLogin string
	simple   map[string]bool
	inherit  []string
	stages   trackerkit.StageSet
	tagMu    sync.Mutex
	tagIDs   map[string]string
}

// SetStages records the workflow's declared stage names so non-stage factory:* tags stay intact.
func (t *Tracker) SetStages(stages []string) { t.stages.Set(stages) }

// New builds a YouTrack tracker. Optional cfg.Extra keys: bot_login (string),
// simple_fields ([]string of fields written as plain values), inherit_fields
// ([]string of parent fields copied to created children).
func New(name string, cfg trackerkit.Config) (*Tracker, error) {
	if cfg.URL == "" || cfg.Project == "" {
		return nil, fmt.Errorf("tracker %q: youtrack requires url and project", name)
	}
	prefix := cfg.LabelPrefix
	if prefix == "" {
		prefix = "stage:"
	}
	t := &Tracker{name: name, cfg: cfg, prefix: prefix, c: trackerkit.NewClient(cfg.URL, "", cfg.TokenEnv), simple: map[string]bool{}, tagIDs: map[string]string{}}
	t.botLogin = trackerkit.Str(cfg.Extra["bot_login"])
	for _, f := range trackerkit.StrList(cfg.Extra["simple_fields"]) {
		t.simple[f] = true
	}
	t.inherit = trackerkit.StrList(cfg.Extra["inherit_fields"])
	return t, nil
}

func (t *Tracker) Name() string { return t.name }

type ytValue struct {
	Name         string `json:"name"`
	Login        string `json:"login"`
	Text         string `json:"text"`
	Presentation string `json:"presentation"`
}

type ytField struct {
	Name  string          `json:"name"`
	Value json.RawMessage `json:"value"`
}

func (f ytField) str() string {
	if len(f.Value) == 0 || string(f.Value) == "null" {
		return ""
	}
	var v ytValue
	if json.Unmarshal(f.Value, &v) == nil && (v.Name != "" || v.Login != "" || v.Text != "" || v.Presentation != "") {
		switch {
		case v.Login != "":
			return v.Login
		case v.Name != "":
			return v.Name
		case v.Presentation != "":
			return v.Presentation
		default:
			return v.Text
		}
	}
	var s string
	if json.Unmarshal(f.Value, &s) == nil {
		return s
	}
	return strings.Trim(string(f.Value), `"`)
}

type ytTag struct {
	ID   string `json:"id"`
	Name string `json:"name"`
}

type ytComment struct {
	ID      string `json:"id"`
	Text    string `json:"text"`
	Created int64  `json:"created"`
	Author  struct {
		Login string `json:"login"`
	} `json:"author"`
}

type ytLink struct {
	Direction string `json:"direction"`
	LinkType  struct {
		Name string `json:"name"`
	} `json:"linkType"`
	Issues []struct {
		ID       string `json:"idReadable"`
		Summary  string `json:"summary"`
		Resolved *int64 `json:"resolved"`
	} `json:"issues"`
}

type ytIssue struct {
	ID           string      `json:"idReadable"`
	Summary      string      `json:"summary"`
	Description  string      `json:"description"`
	Resolved     *int64      `json:"resolved"`
	Updated      int64       `json:"updated"`
	CustomFields []ytField   `json:"customFields"`
	Tags         []ytTag     `json:"tags"`
	Comments     []ytComment `json:"comments"`
	Links        []ytLink    `json:"links"`
}

func (i ytIssue) field(name string) string {
	for _, f := range i.CustomFields {
		if f.Name == name {
			return f.str()
		}
	}
	return ""
}

func (i ytIssue) tagNames() []string {
	out := make([]string, 0, len(i.Tags))
	for _, t := range i.Tags {
		out = append(out, t.Name)
	}
	return out
}

func ms(v int64) time.Time { return time.UnixMilli(v).UTC() }

func (t *Tracker) coreComment(c ytComment) trackerkit.Comment {
	cc := trackerkit.Comment{ID: c.ID, Author: c.Author.Login, Body: c.Text, CreatedAt: ms(c.Created),
		IsBot: strings.Contains(c.Text, "<!-- factory:") || (t.botLogin != "" && c.Author.Login == t.botLogin)}
	if m := slotRe.FindStringSubmatch(c.Text); m != nil {
		cc.Slot = m[1]
	}
	return cc
}

func (t *Tracker) stageOf(tags []string) string { return t.stages.Of(t.prefix, tags) }

func (t *Tracker) issue(ctx context.Context, id string) (ytIssue, error) {
	var is ytIssue
	_, err := t.c.Do(ctx, http.MethodGet, "/api/issues/"+url.PathEscape(id)+"?fields="+url.QueryEscape(issueFld), nil, &is)
	return is, err
}

func (t *Tracker) ReadTask(ctx context.Context, ref core.TaskRef) (core.TaskFacts, error) {
	is, err := t.issue(ctx, ref.ID)
	if err != nil {
		return core.TaskFacts{}, err
	}
	tags := is.tagNames()
	f := core.TaskFacts{
		ID: is.ID, Tracker: t.name, Title: is.Summary, Stage: t.stageOf(tags),
		Fields: map[string]string{}, Closed: is.Resolved != nil, URL: strings.TrimRight(t.cfg.URL, "/") + "/issue/" + is.ID,
	}
	info := trackerkit.TaskInfo{
		Body: is.Description, State: is.field("State"), Labels: tags, Assignee: is.field("Assignee"),
		BlockersClosed: true, ChildrenClosed: true,
	}
	if f.ID == "" {
		f.ID = ref.ID
	}
	for _, cf := range is.CustomFields {
		if v := cf.str(); v != "" {
			f.Fields[cf.Name] = v
		}
	}
	sort.Slice(is.Comments, func(a, b int) bool { return is.Comments[a].Created < is.Comments[b].Created })
	for _, c := range is.Comments {
		info.Comments = append(info.Comments, t.coreComment(c))
	}
	info.LastHumanCommentAfterBot = trackerkit.LastHumanAfterBot(info.Comments)
	applyLinks(&info, is.Links)
	trackerkit.SetTaskData(&f, info)
	return f, nil
}

func quote(v string) string {
	if v != "" && strings.IndexFunc(v, func(r rune) bool {
		return !(r == '-' || r == '_' || r == '.' || (r >= '0' && r <= '9') || (r >= 'a' && r <= 'z') || (r >= 'A' && r <= 'Z'))
	}) < 0 {
		return v
	}
	return "{" + v + "}"
}

func (t *Tracker) query(scope map[string]string, unresolved bool) string {
	q := "project: " + quote(t.cfg.Project)
	if unresolved {
		q += " #Unresolved"
	}
	keys := make([]string, 0, len(scope))
	for k := range scope {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		q += " " + quote(k) + ": " + quote(scope[k])
	}
	return q
}

func (t *Tracker) search(ctx context.Context, query string) ([]ytIssue, error) {
	var all []ytIssue
	for skip := 0; ; skip += pageSize {
		var chunk []ytIssue
		p := fmt.Sprintf("/api/issues?query=%s&fields=%s&$top=%d&$skip=%d", url.QueryEscape(query), url.QueryEscape(issueFld), pageSize, skip)
		if _, err := t.c.Do(ctx, http.MethodGet, p, nil, &chunk); err != nil {
			return nil, err
		}
		all = append(all, chunk...)
		if len(chunk) < pageSize {
			return all, nil
		}
	}
}

func (t *Tracker) ListActive(ctx context.Context, scope map[string]string) ([]core.TaskRef, error) {
	issues, err := t.search(ctx, t.query(scope, true))
	if err != nil {
		return nil, err
	}
	// A shared project holds unrelated issues; only a stage tag makes one a factory task.
	out := make([]core.TaskRef, 0, len(issues))
	for _, i := range issues {
		if t.stageOf(i.tagNames()) == "" {
			continue
		}
		out = append(out, core.TaskRef{Tracker: t.name, ID: i.ID})
	}
	return out, nil
}

// ensureTags resolves tag ids by name using YouTrack's tag search (with an in-process cache)
// instead of paging every tag on the server, creating any tag that does not exist yet.
func (t *Tracker) ensureTags(ctx context.Context, names ...string) (map[string]string, error) {
	ids := make(map[string]string, len(names))
	for _, n := range names {
		t.tagMu.Lock()
		id := t.tagIDs[n]
		t.tagMu.Unlock()
		if id != "" {
			ids[n] = id
			continue
		}
		var found []ytTag
		if _, err := t.c.Do(ctx, http.MethodGet, "/api/tags?fields=id,name&query="+url.QueryEscape(n)+fmt.Sprintf("&$top=%d", pageSize), nil, &found); err != nil {
			return nil, err
		}
		t.tagMu.Lock()
		for _, tg := range found {
			t.tagIDs[tg.Name] = tg.ID
		}
		id = t.tagIDs[n]
		t.tagMu.Unlock()
		if id == "" {
			var created ytTag
			if _, err := t.c.Do(ctx, http.MethodPost, "/api/tags?fields=id,name", map[string]string{"name": n}, &created); err != nil {
				return nil, err
			}
			id = created.ID
			t.tagMu.Lock()
			t.tagIDs[n] = id
			t.tagMu.Unlock()
		}
		ids[n] = id
	}
	return ids, nil
}

func (t *Tracker) EnsureStages(ctx context.Context, stages []string) error {
	names := make([]string, 0, len(stages))
	for _, s := range stages {
		names = append(names, t.prefix+s)
	}
	_, err := t.ensureTags(ctx, names...)
	return err
}

func (t *Tracker) Poll(ctx context.Context, scope map[string]string, since time.Time) ([]core.Event, error) {
	q := t.query(scope, false) + " updated: " + since.UTC().Format("2006-01-02T15:04:05") + " .. *"
	issues, err := t.search(ctx, q)
	if err != nil {
		return nil, err
	}
	var out []core.Event
	for _, i := range issues {
		if !ms(i.Updated).After(since) {
			continue
		}
		ref := core.TaskRef{Tracker: t.name, ID: i.ID}
		out = append(out, core.Event{
			Key:  core.EffectKey(core.EventStageChanged, t.name, i.ID, fmt.Sprint(i.Updated)),
			Kind: core.EventStageChanged, Task: ref, At: ms(i.Updated),
			Data: map[string]any{"stage": t.stageOf(i.tagNames())},
		})
		for _, c := range i.Comments {
			cc := t.coreComment(c)
			if cc.IsBot || !cc.CreatedAt.After(since) {
				continue
			}
			out = append(out, core.Event{
				Key:  core.EffectKey(trackerkit.EventHumanComment, t.name, i.ID, cc.ID),
				Kind: trackerkit.EventHumanComment, Task: ref, At: cc.CreatedAt,
				Data: map[string]any{"comment_id": cc.ID, "author": cc.Author},
			})
		}
	}
	return out, nil
}

// customField renders one custom-field write in the shape YouTrack expects.
func (t *Tracker) customField(name, value string) map[string]any {
	f := map[string]any{"name": name}
	switch {
	case name == "State":
		f["$type"], f["value"] = "StateIssueCustomField", map[string]string{"name": value}
	case name == "Assignee":
		f["$type"], f["value"] = "SingleUserIssueCustomField", map[string]string{"login": value}
	case t.simple[name]:
		f["$type"], f["value"] = "SimpleIssueCustomField", value
	default:
		f["$type"], f["value"] = "SingleEnumIssueCustomField", map[string]string{"name": value}
	}
	return f
}

func (t *Tracker) setFields(ctx context.Context, id string, fields ...map[string]any) error {
	_, err := t.c.Do(ctx, http.MethodPost, "/api/issues/"+url.PathEscape(id)+"?fields=id", map[string]any{"customFields": fields}, nil)
	return err
}

func (t *Tracker) addTag(ctx context.Context, id, tagID string) error {
	_, err := t.c.Do(ctx, http.MethodPost, "/api/issues/"+url.PathEscape(id)+"/tags?fields=id", map[string]string{"id": tagID}, nil)
	return err
}

func (t *Tracker) removeTag(ctx context.Context, id, tagID string) error {
	_, err := t.c.Do(ctx, http.MethodDelete, "/api/issues/"+url.PathEscape(id)+"/tags/"+url.PathEscape(tagID), nil, nil)
	return err
}

// replaceTag ensures tag name is on the issue and removes any other tag for which drop returns true.
func (t *Tracker) replaceTag(ctx context.Context, is ytIssue, name string, drop func(string) bool) error {
	ids, err := t.ensureTags(ctx, name)
	if err != nil {
		return err
	}
	has := false
	for _, tg := range is.Tags {
		if tg.Name == name {
			has = true
		} else if drop != nil && drop(tg.Name) {
			if err := t.removeTag(ctx, is.ID, tg.ID); err != nil {
				return err
			}
		}
	}
	if has {
		return nil
	}
	return t.addTag(ctx, is.ID, ids[name])
}

func prefixDrop(name string, prefixes []string) func(string) bool {
	return func(tg string) bool {
		for _, p := range prefixes {
			if p != "" && strings.HasPrefix(name, p) && strings.HasPrefix(tg, p) {
				return true
			}
		}
		return false
	}
}

func (t *Tracker) Apply(ctx context.Context, eff core.Effect) error {
	id, err := trackerkit.ApplyTarget(eff)
	if err != nil {
		return err
	}
	switch eff.Kind {
	case core.EffectStageSet:
		return t.stageSet(ctx, id, trackerkit.ArgValue(eff))
	case trackerkit.EffectLabelSet:
		l := trackerkit.ArgValue(eff)
		if l == "" {
			return errors.New("label.set requires a value")
		}
		is, err := t.issue(ctx, id)
		if err != nil {
			return err
		}
		return t.replaceTag(ctx, is, l, prefixDrop(l, t.cfg.ScopedPrefix))
	case trackerkit.EffectLabelUnset:
		is, err := t.issue(ctx, id)
		if err != nil {
			return err
		}
		for _, tg := range is.Tags {
			if tg.Name == trackerkit.ArgValue(eff) {
				return t.removeTag(ctx, id, tg.ID)
			}
		}
		return nil
	case trackerkit.EffectFieldSet:
		fs, err := trackerkit.ResolveField(eff.Args)
		if err != nil {
			return err
		}
		return t.setFields(ctx, id, t.customField(fs.Name, fs.Value))
	case trackerkit.EffectAssign:
		return t.setFields(ctx, id, t.customField("Assignee", trackerkit.ArgValue(eff)))
	case trackerkit.EffectCommentPut:
		return t.postComment(ctx, id, trackerkit.CommentBody(eff)+"\n\n"+putMark)
	case trackerkit.EffectCommentUpsert:
		return t.upsertComment(ctx, id, trackerkit.Str(eff.Args["slot"]), trackerkit.CommentBody(eff))
	case trackerkit.EffectIssueCreate:
		return t.createChildren(ctx, id, eff)
	case trackerkit.EffectLessonRecord:
		return t.recordLesson(ctx, id, eff)
	case trackerkit.EffectBlockerPark:
		return t.parkBlocker(ctx, id, eff)
	default:
		return fmt.Errorf("tracker %s: unsupported effect %q", t.name, eff.Kind)
	}
}

func (t *Tracker) stageSet(ctx context.Context, id, stage string) error {
	if stage == "" {
		return errors.New("stage.set requires a value")
	}
	is, err := t.issue(ctx, id)
	if err != nil {
		return err
	}
	if err := t.replaceTag(ctx, is, t.prefix+stage, func(tg string) bool {
		_, ok := t.stages.Parse(t.prefix, tg)
		return ok
	}); err != nil {
		return err
	}
	state := t.cfg.StateMirror[stage]
	if state == "" && stage == "done" {
		state = t.cfg.DoneState
	}
	if state != "" && is.field("State") != state {
		return t.setFields(ctx, id, t.customField("State", state))
	}
	return nil
}

func (t *Tracker) postComment(ctx context.Context, id, text string) error {
	_, err := t.c.Do(ctx, http.MethodPost, "/api/issues/"+url.PathEscape(id)+"/comments?fields=id", map[string]string{"text": text}, nil)
	return err
}

func (t *Tracker) upsertComment(ctx context.Context, id, slot, body string) error {
	if slot == "" {
		return errors.New("comment.upsert requires a slot")
	}
	marker := fmt.Sprintf(slotFmt, slot)
	full := body + "\n\n" + marker
	is, err := t.issue(ctx, id)
	if err != nil {
		return err
	}
	for _, c := range is.Comments {
		if strings.Contains(c.Text, marker) {
			if c.Text == full {
				return nil
			}
			_, err := t.c.Do(ctx, http.MethodPost, "/api/issues/"+url.PathEscape(id)+"/comments/"+url.PathEscape(c.ID)+"?fields=id", map[string]string{"text": full}, nil)
			return err
		}
	}
	return t.postComment(ctx, id, full)
}

func (t *Tracker) recordLesson(ctx context.Context, id string, eff core.Effect) error {
	l, err := trackerkit.LessonFromArgs(eff.Args)
	if err != nil {
		return err
	}
	body := trackerkit.FormatLesson(l) + "\n\n<!-- factory:lesson -->"
	is, err := t.issue(ctx, id)
	if err != nil {
		return err
	}
	dup := false
	for _, c := range is.Comments {
		dup = dup || c.Text == body
	}
	if !dup {
		if err := t.postComment(ctx, id, body); err != nil {
			return err
		}
	}
	return t.replaceTag(ctx, is, trackerkit.LessonLabel, nil)
}

// CreateTask creates a standalone issue; stage maps to a tag and mirrored State like stageSet.
func (t *Tracker) CreateTask(ctx context.Context, spec core.NewTaskSpec) (core.TaskRef, error) {
	if spec.Title == "" {
		return core.TaskRef{}, fmt.Errorf("tracker %s: create task requires a title", t.name)
	}
	fields := core.CloneMap(spec.Fields)
	if fields == nil {
		fields = map[string]string{}
	}
	labels := append([]string(nil), spec.Labels...)
	if spec.Stage != "" {
		labels = append(labels, t.prefix+spec.Stage)
		state := t.cfg.StateMirror[spec.Stage]
		if state == "" && spec.Stage == "done" {
			state = t.cfg.DoneState
		}
		if state != "" {
			fields["State"] = state
		}
	}
	id, err := t.createIssue(ctx, spec.Title, spec.Body, fields, labels)
	if err != nil {
		return core.TaskRef{}, err
	}
	for _, blocker := range spec.BlockedBy {
		blocker = strings.TrimPrefix(strings.TrimSpace(blocker), "#")
		if blocker == "" {
			continue
		}
		// "is required for" on the blocker is the Depend INWARD link ReadTask counts as a blocker.
		if err := t.command(ctx, blocker, "is required for "+id); err != nil {
			return core.TaskRef{}, fmt.Errorf("tracker %s: link blocker %s: %w", t.name, blocker, err)
		}
	}
	return core.TaskRef{Tracker: t.name, ID: id}, nil
}

// createIssue creates an issue with the given custom fields and returns its readable id.
func (t *Tracker) createIssue(ctx context.Context, title, body string, fields map[string]string, tags []string) (string, error) {
	var cfs []map[string]any
	keys := make([]string, 0, len(fields))
	for k := range fields {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		cfs = append(cfs, t.customField(k, fields[k]))
	}
	req := map[string]any{"project": map[string]string{"shortName": t.cfg.Project}, "summary": title, "description": body}
	if len(cfs) > 0 {
		req["customFields"] = cfs
	}
	var out ytIssue
	if _, err := t.c.Do(ctx, http.MethodPost, "/api/issues?fields=idReadable", req, &out); err != nil {
		return "", err
	}
	if len(tags) > 0 {
		ids, err := t.ensureTags(ctx, tags...)
		if err != nil {
			return "", err
		}
		for _, n := range tags {
			if err := t.addTag(ctx, out.ID, ids[n]); err != nil {
				return "", err
			}
		}
	}
	return out.ID, nil
}
