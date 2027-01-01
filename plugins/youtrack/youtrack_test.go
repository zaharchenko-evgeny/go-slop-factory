package youtrack

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"regexp"
	"slices"
	"sort"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit/kittest"
)

type yLink struct{ typ, dir, other string }

type yIssue struct {
	ID       string
	Summary  string
	Desc     string
	Resolved *int64
	Updated  int64
	Fields   map[string]string // custom field name -> value
	Tags     []string          // tag ids
	Comments []yComment
	Links    []yLink
}

type yComment struct {
	ID      string
	Text    string
	Created int64
	Login   string
}

type fakeYT struct {
	onCreate func() // runs before an issue is created
	mu       sync.Mutex
	issues   map[string]*yIssue
	tags     map[string]string // id -> name
	n        int
	clock    int64
	auth     string
	lastQ    string
	writes   []map[string]any // customFields bodies
	tagMakes int
}

func newFake(t *testing.T, extra map[string]any) (*fakeYT, *Tracker) {
	return newFakePrefix(t, "stage:", extra)
}

func newFakePrefix(t *testing.T, prefix string, extra map[string]any) (*fakeYT, *Tracker) {
	f := &fakeYT{issues: map[string]*yIssue{}, tags: map[string]string{}, clock: time.Now().Add(-time.Hour).UnixMilli()}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /api/issues", f.h(f.search))
	mux.HandleFunc("POST /api/issues", f.h(f.create))
	mux.HandleFunc("GET /api/issues/{id}", f.h(f.get))
	mux.HandleFunc("POST /api/issues/{id}", f.h(f.update))
	mux.HandleFunc("POST /api/issues/{id}/tags", f.h(f.addTag))
	mux.HandleFunc("DELETE /api/issues/{id}/tags/{tag}", f.h(f.delTag))
	mux.HandleFunc("POST /api/issues/{id}/comments", f.h(f.comment))
	mux.HandleFunc("POST /api/issues/{id}/comments/{cid}", f.h(f.editComment))
	mux.HandleFunc("GET /api/users/me", f.h(func(w http.ResponseWriter, _ *http.Request) { js(w, 200, map[string]string{"login": "factory"}) }))
	mux.HandleFunc("GET /api/tags", f.h(f.listTags))
	mux.HandleFunc("POST /api/tags", f.h(f.makeTag))
	mux.HandleFunc("POST /api/commands", f.h(f.command))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	t.Setenv("YT_TEST_TOKEN", "perm:abc")
	tr, err := New("yt", trackerkit.Config{
		Adapter: adapter, URL: srv.URL, Project: "PRJ", TokenEnv: "YT_TEST_TOKEN", LabelPrefix: prefix,
		DoneState:    "Done",
		StateMirror:  map[string]string{"in-progress": "In Progress", "done": "Done"},
		ScopedPrefix: []string{"risk:"}, Extra: extra,
	})
	if err != nil {
		t.Fatal(err)
	}
	return f, tr
}

func (f *fakeYT) h(fn func(w http.ResponseWriter, r *http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.auth = r.Header.Get("Authorization")
		f.clock += 1000
		fn(w, r)
	}
}

func js(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fakeYT) add(summary string, fields map[string]string) *yIssue {
	f.n++
	i := &yIssue{ID: "PRJ-" + strconv.Itoa(f.n), Summary: summary, Fields: fields, Updated: f.clock}
	if i.Fields == nil {
		i.Fields = map[string]string{}
	}
	f.issues[i.ID] = i
	return i
}

func (f *fakeYT) tagID(name string) string {
	for id, n := range f.tags {
		if n == name {
			return id
		}
	}
	id := "tg-" + strconv.Itoa(len(f.tags)+1)
	f.tags[id] = name
	return id
}

func (f *fakeYT) tagNames(i *yIssue) []string {
	var out []string
	for _, id := range i.Tags {
		out = append(out, f.tags[id])
	}
	return out
}

func (f *fakeYT) json(i *yIssue) map[string]any {
	var cfs []map[string]any
	names := make([]string, 0)
	for k := range i.Fields {
		names = append(names, k)
	}
	sort.Strings(names)
	for _, k := range names {
		v := map[string]any{"name": i.Fields[k]}
		if k == "Assignee" {
			v = map[string]any{"login": i.Fields[k]}
		}
		cfs = append(cfs, map[string]any{"name": k, "value": v})
	}
	tags := []map[string]string{}
	for _, id := range i.Tags {
		tags = append(tags, map[string]string{"id": id, "name": f.tags[id]})
	}
	cs := []map[string]any{}
	for _, c := range i.Comments {
		cs = append(cs, map[string]any{"id": c.ID, "text": c.Text, "created": c.Created, "author": map[string]string{"login": c.Login}})
	}
	links := []map[string]any{}
	for _, l := range i.Links {
		o := f.issues[l.other]
		links = append(links, map[string]any{"direction": l.dir, "linkType": map[string]string{"name": l.typ},
			"issues": []map[string]any{{"idReadable": o.ID, "summary": o.Summary, "resolved": o.Resolved}}})
	}
	return map[string]any{"idReadable": i.ID, "summary": i.Summary, "description": i.Desc, "resolved": i.Resolved,
		"updated": i.Updated, "customFields": cfs, "tags": tags, "comments": cs, "links": links}
}

var qRe = regexp.MustCompile(`(#Unresolved)|(\w+): (\{[^}]*\}|\S+)`)

func (f *fakeYT) search(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query().Get("query")
	f.lastQ = q
	unresolved := false
	conds := map[string]string{}
	var since int64
	for _, m := range qRe.FindAllStringSubmatch(q, -1) {
		switch {
		case m[1] != "":
			unresolved = true
		case m[2] == "project", m[2] == "by":
		case m[2] == "updated":
			ts, err := time.Parse("2006-01-02T15:04:05", m[3])
			if err == nil {
				since = ts.UnixMilli()
			}
		default:
			conds[m[2]] = strings.Trim(m[3], "{}")
		}
	}
	var ids []string
	for id := range f.issues {
		ids = append(ids, id)
	}
	sort.Slice(ids, func(a, b int) bool {
		return len(ids[a]) < len(ids[b]) || (len(ids[a]) == len(ids[b]) && ids[a] < ids[b])
	})
	out := []map[string]any{}
	for _, id := range ids {
		i := f.issues[id]
		if unresolved && i.Resolved != nil || i.Updated < since {
			continue
		}
		ok := true
		for k, v := range conds {
			ok = ok && i.Fields[k] == v
		}
		if ok {
			out = append(out, f.json(i))
		}
	}
	if strings.HasSuffix(q, "sort by: created desc") {
		slices.Reverse(out)
	}
	top, _ := strconv.Atoi(r.URL.Query().Get("$top"))
	skip, _ := strconv.Atoi(r.URL.Query().Get("$skip"))
	if skip > len(out) {
		skip = len(out)
	}
	out = out[skip:]
	if top > 0 && top < len(out) {
		out = out[:top]
	}
	js(w, 200, out)
}

func (f *fakeYT) get(w http.ResponseWriter, r *http.Request) {
	i := f.issues[r.PathValue("id")]
	if i == nil {
		js(w, 404, map[string]string{"error": "Not Found"})
		return
	}
	js(w, 200, f.json(i))
}

func (f *fakeYT) applyFields(i *yIssue, cfs []map[string]any) {
	for _, cf := range cfs {
		name := cf["name"].(string)
		switch v := cf["value"].(type) {
		case map[string]any:
			if l, ok := v["login"]; ok {
				i.Fields[name] = l.(string)
			} else {
				i.Fields[name] = v["name"].(string)
			}
		case string:
			i.Fields[name] = v
		}
		if name == "State" && (i.Fields[name] == "Done") {
			now := f.clock
			i.Resolved = &now
		}
	}
	i.Updated = f.clock
}

func (f *fakeYT) update(w http.ResponseWriter, r *http.Request) {
	i := f.issues[r.PathValue("id")]
	if i == nil {
		js(w, 404, map[string]string{"error": "Not Found"})
		return
	}
	var b struct {
		CustomFields []map[string]any `json:"customFields"`
	}
	_ = json.NewDecoder(r.Body).Decode(&b)
	for _, cf := range b.CustomFields {
		f.writes = append(f.writes, cf)
	}
	f.applyFields(i, b.CustomFields)
	js(w, 200, map[string]string{"id": i.ID})
}

func (f *fakeYT) create(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Project      map[string]string `json:"project"`
		Summary      string            `json:"summary"`
		Description  string            `json:"description"`
		CustomFields []map[string]any  `json:"customFields"`
	}
	_ = json.NewDecoder(r.Body).Decode(&b)
	if f.onCreate != nil {
		f.onCreate()
	}
	i := f.add(b.Summary, nil)
	i.Desc = b.Description
	f.applyFields(i, b.CustomFields)
	js(w, 200, map[string]string{"idReadable": i.ID})
}

func (f *fakeYT) addTag(w http.ResponseWriter, r *http.Request) {
	i := f.issues[r.PathValue("id")]
	if i == nil {
		js(w, 404, map[string]string{"error": "Not Found"})
		return
	}
	var b map[string]string
	_ = json.NewDecoder(r.Body).Decode(&b)
	i.Tags = append(i.Tags, b["id"])
	i.Updated = f.clock
	js(w, 200, map[string]string{})
}

func (f *fakeYT) delTag(w http.ResponseWriter, r *http.Request) {
	i := f.issues[r.PathValue("id")]
	if i == nil {
		js(w, 404, map[string]string{"error": "Not Found"})
		return
	}
	for k, id := range i.Tags {
		if id == r.PathValue("tag") {
			i.Tags = append(i.Tags[:k], i.Tags[k+1:]...)
		}
	}
	i.Updated = f.clock
	w.WriteHeader(204)
}

func (f *fakeYT) comment(w http.ResponseWriter, r *http.Request) {
	i := f.issues[r.PathValue("id")]
	if i == nil {
		js(w, 404, map[string]string{"error": "Not Found"})
		return
	}
	var b map[string]string
	_ = json.NewDecoder(r.Body).Decode(&b)
	i.Comments = append(i.Comments, yComment{ID: fmt.Sprintf("c%d", len(i.Comments)+1), Text: b["text"], Created: f.clock, Login: "factory"})
	i.Updated = f.clock
	js(w, 200, map[string]string{})
}

func (f *fakeYT) editComment(w http.ResponseWriter, r *http.Request) {
	i := f.issues[r.PathValue("id")]
	var b map[string]string
	_ = json.NewDecoder(r.Body).Decode(&b)
	for k := range i.Comments {
		if i.Comments[k].ID == r.PathValue("cid") {
			i.Comments[k].Text = b["text"]
		}
	}
	js(w, 200, map[string]string{})
}

func (f *fakeYT) listTags(w http.ResponseWriter, r *http.Request) {
	out := []map[string]string{}
	var ids []string
	for id := range f.tags {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		out = append(out, map[string]string{"id": id, "name": f.tags[id]})
	}
	js(w, 200, out)
}

func (f *fakeYT) makeTag(w http.ResponseWriter, r *http.Request) {
	var b map[string]string
	_ = json.NewDecoder(r.Body).Decode(&b)
	f.tagMakes++
	js(w, 200, map[string]string{"id": f.tagID(b["name"]), "name": b["name"]})
}

func (f *fakeYT) command(w http.ResponseWriter, r *http.Request) {
	var b struct {
		Query  string              `json:"query"`
		Issues []map[string]string `json:"issues"`
	}
	_ = json.NewDecoder(r.Body).Decode(&b)
	me := b.Issues[0]["idReadable"]
	switch {
	case strings.HasPrefix(b.Query, "subtask of "):
		p := strings.TrimPrefix(b.Query, "subtask of ")
		f.issues[p].Links = append(f.issues[p].Links, yLink{"Subtask", "OUTWARD", me})
		f.issues[me].Links = append(f.issues[me].Links, yLink{"Subtask", "INWARD", p})
	case strings.HasPrefix(b.Query, "is required for "):
		p := strings.TrimPrefix(b.Query, "is required for ")
		f.issues[p].Links = append(f.issues[p].Links, yLink{"Depend", "INWARD", me})
		f.issues[me].Links = append(f.issues[me].Links, yLink{"Depend", "OUTWARD", p})
	default:
		js(w, 400, map[string]string{"error": "bad command"})
		return
	}
	js(w, 200, map[string]string{})
}

func eff(kind, id string, args map[string]any) core.Effect {
	return core.Effect{Key: kind, Kind: kind, Target: core.Ref{Kind: "task", Tracker: "yt", ID: id}, Args: args}
}

func apply(t *testing.T, tr *Tracker, e core.Effect) {
	t.Helper()
	if err := tr.Apply(context.Background(), e); err != nil {
		t.Fatalf("apply %s: %v", e.Kind, err)
	}
}

func read(t *testing.T, tr *Tracker, id string) core.TaskFacts {
	t.Helper()
	f, err := tr.ReadTask(context.Background(), core.TaskRef{ID: id})
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func TestListActiveBuildsScopedQueryAndSkipsResolved(t *testing.T) {
	f, tr := newFake(t, nil)
	a := f.add("a", map[string]string{"Subsystem": "Harbor"})
	a.Tags = []string{f.tagID("stage:todo")}
	b := f.add("b", map[string]string{"Subsystem": "Other"})
	b.Tags = []string{f.tagID("stage:todo")}
	done := f.add("c", map[string]string{"Subsystem": "Harbor"})
	done.Tags = []string{f.tagID("stage:todo")}
	now := int64(1)
	done.Resolved = &now
	refs, err := tr.ListActive(context.Background(), map[string]string{"Subsystem": "Harbor"})
	if err != nil || len(refs) != 1 || refs[0].ID != "PRJ-1" || refs[0].Tracker != "yt" {
		t.Fatalf("refs=%v err=%v", refs, err)
	}
	if f.lastQ != "project: PRJ #Unresolved Subsystem: Harbor" || f.auth != "Bearer perm:abc" {
		t.Fatalf("query %q auth %q", f.lastQ, f.auth)
	}
	if got := tr.query(map[string]string{"Subsystem": "Harbor X"}, true); got != "project: PRJ #Unresolved Subsystem: {Harbor X}" {
		t.Fatalf("quoted query %q", got)
	}
}

func TestListActivePaginates(t *testing.T) {
	f, tr := newFake(t, nil)
	for i := 0; i < 230; i++ {
		if i := f.add("t", nil); i != nil {
			i.Tags = []string{f.tagID("stage:todo")}
		}
	}
	refs, err := tr.ListActive(context.Background(), nil)
	if err != nil || len(refs) != 230 {
		t.Fatalf("got %d err %v", len(refs), err)
	}
}

func TestListActiveSkipsIssuesWithoutStageTag(t *testing.T) {
	f, tr := newFake(t, nil)
	plain := f.add("just a bug", map[string]string{"Subsystem": "Harbor"})
	plain.Tags = []string{f.tagID("bug")}
	staged := f.add("todo", map[string]string{"Subsystem": "Harbor"})
	staged.Tags = []string{f.tagID("stage:todo")}
	refs, err := tr.ListActive(context.Background(), nil)
	if err != nil || len(refs) != 1 || refs[0].ID != staged.ID {
		t.Fatalf("refs=%v err=%v", refs, err)
	}
}

func TestFactoryPrefixIgnoresLessonTag(t *testing.T) {
	f, tr := newFakePrefix(t, "factory:", nil)
	lesson := f.add("lesson", nil)
	lesson.Tags = []string{f.tagID(trackerkit.LessonLabel)}
	blocked := f.add("blocked", nil)
	blocked.Tags = []string{f.tagID("factory:blocked")}
	if got := read(t, tr, lesson.ID).Stage; got != "" {
		t.Fatalf("lesson stage = %q, want empty", got)
	}
	refs, err := tr.ListActive(context.Background(), nil)
	if err != nil || len(refs) != 1 || refs[0].ID != blocked.ID {
		t.Fatalf("refs=%v err=%v", refs, err)
	}
}

func TestReadTaskMapsStateStageFieldsAndComments(t *testing.T) {
	f, tr := newFake(t, map[string]any{"bot_login": "factory"})
	i := f.add("Fix", map[string]string{"State": "Won't fix", "Assignee": "alice", "Subsystem": "Harbor"})
	i.Desc = "desc"
	i.Tags = []string{f.tagID("stage:review"), f.tagID("bug")}
	i.Comments = []yComment{
		{ID: "c1", Text: "plan", Created: 1000, Login: "factory"},
		{ID: "c2", Text: "ok\n<!-- factory:slot:x -->", Created: 500, Login: "someone"},
		{ID: "c3", Text: "thanks", Created: 3000, Login: "bob"},
	}
	got := read(t, tr, "PRJ-1")
	if trackerkit.State(got) != "Won't fix" || got.Stage != "review" || trackerkit.Assignee(got) != "alice" || got.Title != "Fix" || trackerkit.Body(got) != "desc" ||
		got.Fields["Subsystem"] != "Harbor" || !trackerkit.HasLabel(got, "bug") || got.Closed {
		t.Fatalf("facts %+v", got)
	}
	if len(trackerkit.Comments(got)) != 3 || trackerkit.Comments(got)[0].ID != "c2" || trackerkit.Comments(got)[0].Slot != "x" || !trackerkit.Comments(got)[1].IsBot || trackerkit.Comments(got)[2].IsBot || !trackerkit.ReadTaskData(got).LastHumanCommentAfterBot {
		t.Fatalf("comments %+v", trackerkit.Comments(got))
	}
	if _, err := tr.ReadTask(context.Background(), core.TaskRef{ID: "PRJ-99"}); err == nil {
		t.Fatal("missing issue must error")
	}
}

func TestStageSetSwapsTagsMirrorsStateAndResolves(t *testing.T) {
	f, tr := newFake(t, nil)
	i := f.add("T", map[string]string{"State": "Open"})
	if err := tr.EnsureStages(context.Background(), []string{"todo", "in-progress", "done"}); err != nil {
		t.Fatal(err)
	}
	if err := tr.EnsureStages(context.Background(), []string{"todo", "in-progress", "done"}); err != nil || f.tagMakes != 3 {
		t.Fatalf("tag creation not idempotent: makes=%d err=%v", f.tagMakes, err)
	}
	i.Tags = []string{f.tagID("stage:todo"), f.tagID("keep")}
	apply(t, tr, eff(core.EffectStageSet, "PRJ-1", map[string]any{"value": "in-progress"}))
	if got := f.tagNames(i); !reflect.DeepEqual(got, []string{"keep", "stage:in-progress"}) || i.Fields["State"] != "In Progress" || i.Resolved != nil {
		t.Fatalf("tags=%v state=%s", got, i.Fields["State"])
	}
	apply(t, tr, eff(core.EffectStageSet, "PRJ-1", map[string]any{"value": "done"}))
	got := read(t, tr, "PRJ-1")
	if !got.Closed || trackerkit.State(got) != "Done" || got.Stage != "done" {
		t.Fatalf("facts %+v", got)
	}
	before := len(f.writes)
	apply(t, tr, eff(core.EffectStageSet, "PRJ-1", map[string]any{"value": "done"}))
	if len(f.writes) != before {
		t.Fatal("State rewritten although unchanged")
	}
	if f.writes[0]["$type"] != "StateIssueCustomField" {
		t.Fatalf("write %v", f.writes[0])
	}
}

func TestScopedLabelsFieldsAndAssign(t *testing.T) {
	f, tr := newFake(t, map[string]any{"simple_fields": []any{"Estimate"}})
	i := f.add("T", nil)
	apply(t, tr, eff(trackerkit.EffectLabelSet, "PRJ-1", map[string]any{"value": "risk:low"}))
	apply(t, tr, eff(trackerkit.EffectLabelSet, "PRJ-1", map[string]any{"value": "bug"}))
	apply(t, tr, eff(trackerkit.EffectLabelSet, "PRJ-1", map[string]any{"value": "risk:high"}))
	apply(t, tr, eff(trackerkit.EffectLabelSet, "PRJ-1", map[string]any{"value": "risk:high"}))
	if got := f.tagNames(i); !reflect.DeepEqual(got, []string{"bug", "risk:high"}) {
		t.Fatalf("tags %v", got)
	}
	apply(t, tr, eff(trackerkit.EffectLabelUnset, "PRJ-1", map[string]any{"value": "bug"}))
	apply(t, tr, eff(trackerkit.EffectLabelUnset, "PRJ-1", map[string]any{"value": "bug"}))
	if got := f.tagNames(i); !reflect.DeepEqual(got, []string{"risk:high"}) {
		t.Fatalf("tags %v", got)
	}
	sizes := map[string]any{"XS": 50, "S": 150, "M": 400}
	apply(t, tr, eff(trackerkit.EffectFieldSet, "PRJ-1", map[string]any{"name": "Effort", "from": 120, "sizes": sizes}))
	apply(t, tr, eff(trackerkit.EffectFieldSet, "PRJ-1", map[string]any{"name": "Estimate", "value": "5"}))
	apply(t, tr, eff(trackerkit.EffectAssign, "PRJ-1", map[string]any{"value": "carol"}))
	if i.Fields["Effort"] != "S" || i.Fields["Estimate"] != "5" || i.Fields["Assignee"] != "carol" {
		t.Fatalf("fields %v", i.Fields)
	}
	if got := read(t, tr, "PRJ-1"); trackerkit.Assignee(got) != "carol" {
		t.Fatalf("assignee %q", trackerkit.Assignee(got))
	}
}

func TestCommentPutUpsertAndLesson(t *testing.T) {
	f, tr := newFake(t, nil)
	i := f.add("T", nil)
	apply(t, tr, eff(trackerkit.EffectCommentUpsert, "PRJ-1", map[string]any{"slot": "status", "body": "v1"}))
	apply(t, tr, eff(trackerkit.EffectCommentUpsert, "PRJ-1", map[string]any{"slot": "status", "body": "v2"}))
	apply(t, tr, eff(trackerkit.EffectCommentPut, "PRJ-1", map[string]any{"body": "note"}))
	l := map[string]any{"scope": "project", "target": "AGENTS.md", "text": "run tests"}
	apply(t, tr, eff(trackerkit.EffectLessonRecord, "PRJ-1", l))
	apply(t, tr, eff(trackerkit.EffectLessonRecord, "PRJ-1", l))
	if len(i.Comments) != 3 || !strings.HasPrefix(i.Comments[0].Text, "v2") {
		t.Fatalf("comments %+v", i.Comments)
	}
	got := read(t, tr, "PRJ-1")
	if !trackerkit.HasLabel(got, "factory:lesson") {
		t.Fatalf("labels %v", trackerkit.Labels(got))
	}
	for _, c := range trackerkit.Comments(got) {
		if !c.IsBot {
			t.Fatalf("factory comment not bot: %+v", c)
		}
	}
	if err := tr.Apply(context.Background(), eff(trackerkit.EffectCommentUpsert, "PRJ-1", map[string]any{"body": "x"})); err == nil {
		t.Fatal("slot required")
	}
}

func TestIssueCreateAndBlockerPark(t *testing.T) {
	f, tr := newFake(t, map[string]any{"inherit_fields": []any{"Subsystem"}})
	p := f.add("parent", map[string]string{"Subsystem": "Harbor"})
	args := map[string]any{"children": []any{map[string]any{"title": "child", "body": "do it", "labels": []any{"x"}, "fields": map[string]any{"Area": "ui"}}}}
	apply(t, tr, eff(trackerkit.EffectIssueCreate, "PRJ-1", args))
	apply(t, tr, eff(trackerkit.EffectIssueCreate, "PRJ-1", args)) // idempotent
	if len(f.issues) != 2 {
		t.Fatalf("issues %d", len(f.issues))
	}
	c := f.issues["PRJ-2"]
	if c.Summary != "child" || c.Desc != "do it" || c.Fields["Subsystem"] != "Harbor" || c.Fields["Area"] != "ui" || !reflect.DeepEqual(f.tagNames(c), []string{"x"}) {
		t.Fatalf("child %+v tags %v", c, f.tagNames(c))
	}
	if trackerkit.ReadTaskData(read(t, tr, "PRJ-1")).ChildrenClosed {
		t.Fatal("child open")
	}
	now := int64(1)
	c.Resolved = &now
	if !trackerkit.ReadTaskData(read(t, tr, "PRJ-1")).ChildrenClosed {
		t.Fatal("child resolved")
	}

	apply(t, tr, eff(trackerkit.EffectBlockerPark, "PRJ-1", map[string]any{"title": "creds", "reason": "need token"}))
	apply(t, tr, eff(trackerkit.EffectBlockerPark, "PRJ-1", map[string]any{"title": "creds", "reason": "need token"}))
	got := read(t, tr, "PRJ-1")
	if len(f.issues) != 3 || trackerkit.ReadTaskData(got).BlockersClosed || !trackerkit.HasLabel(got, "factory:blocked") {
		t.Fatalf("issues=%d facts=%+v", len(f.issues), got)
	}
	f.issues["PRJ-3"].Resolved = &now
	if !trackerkit.ReadTaskData(read(t, tr, "PRJ-1")).BlockersClosed {
		t.Fatal("blocker resolved")
	}
	_ = p
}

func TestPollEmitsStageAndHumanCommentEvents(t *testing.T) {
	f, tr := newFake(t, nil)
	f.add("old", map[string]string{"Subsystem": "Harbor"})
	f.clock += 60_000
	since := time.UnixMilli(f.clock).UTC().Add(-time.Second).Truncate(time.Second)
	f.clock += 60_000
	i := f.add("new", map[string]string{"Subsystem": "Harbor"})
	i.Tags = []string{f.tagID("stage:review")}
	i.Comments = []yComment{
		{ID: "c1", Text: "hi", Created: f.clock, Login: "bob"},
		{ID: "c2", Text: "x\n<!-- factory:put -->", Created: f.clock, Login: "factory"},
	}
	evs, err := tr.Poll(context.Background(), map[string]string{"Subsystem": "Harbor"}, since)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]int{}
	for _, e := range evs {
		kinds[e.Kind]++
		if e.Task.ID != "PRJ-2" {
			t.Fatalf("event for %v", e.Task)
		}
	}
	if kinds[core.EventStageChanged] != 1 || kinds[trackerkit.EventHumanComment] != 1 || !strings.Contains(f.lastQ, "updated: ") {
		t.Fatalf("kinds %v q=%q", kinds, f.lastQ)
	}
}

func TestConfigErrorsUnsupportedEffectAndPlugin(t *testing.T) {
	_, tr := newFake(t, nil)
	if err := tr.Apply(context.Background(), eff("bogus", "PRJ-1", nil)); err == nil {
		t.Fatal("unsupported effect must error")
	}
	if _, err := New("x", trackerkit.Config{Adapter: adapter, URL: "http://x"}); err == nil {
		t.Fatal("project required")
	}
	r := core.NewRegistry()
	if err := r.Register(Plugin()); err != nil || !r.HasTracker("youtrack") {
		t.Fatalf("register: %v", err)
	}
}

func TestCreateTaskSetsFieldsStageTagAndMirroredState(t *testing.T) {
	f, tr := newFake(t, nil)
	ctx := context.Background()
	var _ core.TaskCreator = tr
	if _, err := tr.CreateTask(ctx, core.NewTaskSpec{Body: "x"}); err == nil {
		t.Fatal("expected error for empty title")
	}
	if len(f.issues) != 0 {
		t.Fatalf("empty title must not create an issue: %v", f.issues)
	}
	fields := map[string]string{"Subsystem": "Harbor"}
	ref, err := tr.CreateTask(ctx, core.NewTaskSpec{Title: "Root", Body: "do it", Stage: "in-progress", Labels: []string{"bug"}, Fields: fields})
	if err != nil {
		t.Fatal(err)
	}
	if _, ok := fields["State"]; ok {
		t.Fatal("CreateTask must not mutate spec.Fields")
	}
	if ref != (core.TaskRef{Tracker: "yt", ID: "PRJ-1"}) {
		t.Fatalf("ref = %+v", ref)
	}
	if got := f.tagNames(f.issues["PRJ-1"]); !reflect.DeepEqual(got, []string{"bug", "stage:in-progress"}) {
		t.Fatalf("tags = %v", got)
	}
	got := read(t, tr, ref.ID)
	if got.Title != "Root" || trackerkit.Body(got) != "do it" || got.Stage != "in-progress" || trackerkit.State(got) != "In Progress" || got.Closed || got.Fields["Subsystem"] != "Harbor" {
		t.Fatalf("facts %+v", got)
	}
	if refs, err := tr.ListActive(ctx, nil); err != nil || len(refs) != 1 || refs[0] != ref {
		t.Fatalf("active = %v err %v", refs, err)
	}
}

func TestYouTrackKittest(t *testing.T) {
	opts := kittest.Options{
		TrackerName:       "yt",
		TaskID:            "PRJ-1",
		SecondTaskID:      "PRJ-2",
		NoHistory:         true,
		IgnoreExtraLabels: true,
		MarkerInBody:      true,
		GeneratedIDs:      true,
		Now:               func() time.Time { return time.Now().UTC() },
	}
	kittest.RunWithOptions(t, opts, func(t *testing.T) kittest.Harness {
		f, tr := newFake(t, map[string]any{"inherit_fields": []string{"Subsystem"}})
		f.mu.Lock()
		f.clock = time.Now().UTC().UnixMilli()
		f.mu.Unlock()
		return kittest.Harness{
			Tracker: tr,
			Put: func(tk *trackerkit.Task) {
				f.mu.Lock()
				defer f.mu.Unlock()
				f.clock += 1000
				if suf, ok := strings.CutPrefix(tk.ID, "PRJ-"); ok {
					if n, err := strconv.Atoi(suf); err == nil && n > f.n {
						f.n = n
					}
				}
				var tags []string
				if tk.Stage != "" {
					tags = append(tags, f.tagID("stage:"+tk.Stage))
				}
				for _, l := range tk.Labels {
					tags = append(tags, f.tagID(l))
				}
				fields := map[string]string{}
				for k, v := range tk.Fields {
					fields[k] = v
				}
				f.issues[tk.ID] = &yIssue{ID: tk.ID, Summary: tk.Title, Desc: tk.Body, Fields: fields, Tags: tags, Updated: f.clock}
			},
			Edit: func(id string, fn func(*trackerkit.Task)) {
				f.mu.Lock()
				defer f.mu.Unlock()
				f.clock += 1000
				is := f.issues[id]
				tk := &trackerkit.Task{ID: id, Title: is.Summary, Body: is.Desc}
				for _, c := range is.Comments {
					tk.Comments = append(tk.Comments, trackerkit.Comment{ID: c.ID, Author: c.Login, Body: c.Text, CreatedAt: ms(c.Created)})
				}
				oldLen := len(tk.Comments)
				fn(tk)
				for _, c := range tk.Comments[oldLen:] {
					is.Comments = append(is.Comments, yComment{ID: c.ID, Text: c.Body, Created: f.clock, Login: c.Author})
				}
				is.Updated = f.clock
			},
			StageLess: func() []string {
				f.mu.Lock()
				defer f.mu.Unlock()
				var out []string
				for id, i := range f.issues {
					staged := i.Resolved == nil && slices.ContainsFunc(i.Tags, func(tg string) bool { return strings.HasPrefix(f.tags[tg], "stage:") })
					if i.Resolved == nil && !staged {
						out = append(out, id)
					}
				}
				sort.Strings(out)
				return out
			},
		}
	})
}

func TestSetStagesPreservesNonStagePrefixedTags(t *testing.T) {
	f, tr := newFake(t, nil)
	tr.SetStages([]string{"in-dev", "in-review"})
	i := f.add("Task", nil)
	i.Tags = []string{f.tagID("stage:implement-small"), f.tagID("stage:in-dev")}

	got := read(t, tr, i.ID)
	if got.Stage != "in-dev" {
		t.Fatalf("Stage = %q, want in-dev (non-stage tag must not shadow stage)", got.Stage)
	}
	apply(t, tr, eff(core.EffectStageSet, i.ID, map[string]any{"value": "in-review"}))
	got = read(t, tr, i.ID)
	if got.Stage != "in-review" {
		t.Fatalf("Stage after stage.set = %q, want in-review", got.Stage)
	}
	if !trackerkit.HasLabel(got, "stage:implement-small") {
		t.Fatalf("non-stage prefixed tag was stripped by stage.set: labels=%v", trackerkit.ReadTaskData(got).Labels)
	}
	if trackerkit.HasLabel(got, "stage:in-dev") {
		t.Fatalf("old stage tag was not removed: labels=%v", trackerkit.ReadTaskData(got).Labels)
	}
}

func TestReadTaskStageHistoryAndAttempts(t *testing.T) {
	t1 := time.Date(2026, 12, 21, 18, 0, 0, 0, time.UTC)
	t2 := t1.Add(30 * time.Minute)
	t3 := t1.Add(90 * time.Minute)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/issues/LME-99":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"idReadable": "LME-99",
				"summary":    "Stalled task",
				"updated":    t3.UnixMilli(),
				"tags":       []map[string]string{{"id": "1", "name": "factory:in-dev"}, {"id": "2", "name": "factory:implement-small"}},
			})
		case "/api/issues/LME-99/activities":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"timestamp": t1.UnixMilli(), "author": map[string]string{"login": "alice"}, "added": []map[string]string{{"name": "factory:triage"}}},
				{"timestamp": t2.UnixMilli(), "author": map[string]string{"login": "alice"}, "added": []map[string]string{{"name": "factory:in-dev"}, {"name": "factory:implement-small"}}},
				{"timestamp": t3.UnixMilli(), "author": map[string]string{"login": "bob"}, "added": []map[string]string{{"name": "factory:implement-small"}}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tr, err := New("lme", trackerkit.Config{URL: srv.URL, Project: "LME", LabelPrefix: "factory:"})
	if err != nil {
		t.Fatal(err)
	}
	tr.SetStages([]string{"triage", "in-dev", "in-review"})
	got, err := tr.ReadTask(context.Background(), core.TaskRef{Tracker: "lme", ID: "LME-99"})
	if err != nil {
		t.Fatalf("ReadTask: %v", err)
	}
	if !got.StageSince.Equal(t3) {
		t.Fatalf("StageSince = %v, want %v", got.StageSince, t3)
	}
	if got.StageAttempts != 2 {
		t.Fatalf("StageAttempts = %d, want 2", got.StageAttempts)
	}
	if hist := trackerkit.History(got); len(hist) != 2 || hist[0].Stage != "triage" || hist[1].Stage != "in-dev" {
		t.Fatalf("History = %+v", hist)
	}
}

func TestReadTaskStageAttemptsResetsAfterLeavingStage(t *testing.T) {
	t0 := time.Date(2026, 12, 21, 18, 0, 0, 0, time.UTC)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/api/issues/LME-100":
			_ = json.NewEncoder(w).Encode(map[string]any{
				"idReadable": "LME-100",
				"summary":    "Multi-round review",
				"updated":    t0.Add(3 * time.Hour).UnixMilli(),
				"tags":       []map[string]string{{"id": "1", "name": "factory:in-review"}},
			})
		case "/api/issues/LME-100/activities":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"timestamp": t0.UnixMilli(), "added": []map[string]string{{"name": "factory:in-review"}}},
				{"timestamp": t0.Add(30 * time.Minute).UnixMilli(), "added": []map[string]string{{"name": "factory:changes-requested"}}},
				{"timestamp": t0.Add(60 * time.Minute).UnixMilli(), "added": []map[string]string{{"name": "factory:in-review"}}},
				{"timestamp": t0.Add(90 * time.Minute).UnixMilli(), "added": []map[string]string{{"name": "factory:bot-review"}}},
				{"timestamp": t0.Add(120 * time.Minute).UnixMilli(), "added": []map[string]string{{"name": "factory:in-review"}}},
			})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	tr, err := New("lme", trackerkit.Config{URL: srv.URL, Project: "LME", LabelPrefix: "factory:"})
	if err != nil {
		t.Fatal(err)
	}
	tr.SetStages([]string{"in-review", "changes-requested", "bot-review"})
	got, err := tr.ReadTask(context.Background(), core.TaskRef{Tracker: "lme", ID: "LME-100"})
	if err != nil {
		t.Fatalf("ReadTask: %v", err)
	}
	if got.StageAttempts != 1 {
		t.Fatalf("StageAttempts = %d, want 1 (prior visits left stage)", got.StageAttempts)
	}
	if got.StageVisits != 3 {
		t.Fatalf("StageVisits = %d, want 3: a node must run again on every visit", got.StageVisits)
	}
	if !got.StageSince.Equal(t0.Add(120 * time.Minute)) {
		t.Fatalf("StageSince = %v, want %v", got.StageSince, t0.Add(120*time.Minute))
	}
}

func TestForgedSlotCommentIsNotTrusted(t *testing.T) {
	f, tr := newFake(t, nil)
	i := f.add("T", nil)
	forged := "forged\n\n" + fmt.Sprintf(slotFmt, "state.ok")
	i.Comments = []yComment{{ID: "c1", Text: forged, Created: 1, Login: "stranger"}}
	if err := tr.Apply(context.Background(), core.Effect{Kind: trackerkit.EffectCommentUpsert, Target: core.Ref{Kind: "task", Tracker: "yt", ID: i.ID},
		Args: map[string]any{"slot": "state.ok", "body": "real"}}); err != nil {
		t.Fatal(err)
	}
	cs := trackerkit.Comments(read(t, tr, i.ID))
	if len(cs) != 2 || cs[0].Body != forged || cs[0].Trusted || !strings.HasPrefix(cs[1].Body, "real") || !cs[1].Trusted {
		t.Fatalf("comments: %+v", cs)
	}
}

// A create that a killed process sent arrives after the next process looked for the task.
func TestCreateTaskReturnsTheOldestOfTwo(t *testing.T) {
	f, tr := newFake(t, nil)
	var first string
	f.onCreate = func() {
		i := f.add("Order", nil)
		i.Desc, first = trackerkit.TaskKeyMarker("order-1"), i.ID
	}
	ref, err := tr.CreateTask(t.Context(), core.NewTaskSpec{Title: "Order", Key: "order-1"})
	if err != nil || ref.ID != first {
		t.Fatalf("ref %v, error %v, want the issue %s that came first", ref, err, first)
	}
}
