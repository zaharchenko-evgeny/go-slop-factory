package github

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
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

// fakeGH is a small stateful GitHub Issues API.
type fakeGH struct {
	mu       sync.Mutex
	issues   map[int]*fIssue
	labels   map[string]bool
	comments map[int][]*fComment
	nextID   int64
	nextNum  int
	auth     string
	creates  int // label create calls
	events   map[int][]ghIssueEvent
	now      time.Time
	onCreate func() // runs before an issue is created
}

type fIssue struct {
	Number    int
	Title     string
	Body      string
	State     string
	Labels    []string
	Assignees []string
	UpdatedAt time.Time
	PR        bool
}

type fComment struct {
	ID        int64
	Body      string
	User      string
	Type      string
	CreatedAt time.Time
}

func newFake(t *testing.T) (*fakeGH, *Tracker) { return newFakePrefix(t, "stage:") }

func newFakePrefix(t *testing.T, prefix string) (*fakeGH, *Tracker) {
	f := &fakeGH{issues: map[int]*fIssue{}, labels: map[string]bool{}, comments: map[int][]*fComment{}, events: map[int][]ghIssueEvent{}, now: time.Now().UTC().Add(-time.Hour)}
	mux := http.NewServeMux()
	p := "/repos/o/r"
	mux.HandleFunc("GET "+p+"/issues", f.h(f.listIssues))
	mux.HandleFunc("POST "+p+"/issues", f.h(f.createIssue))
	mux.HandleFunc("GET "+p+"/issues/{n}", f.h(f.getIssue))
	mux.HandleFunc("PATCH "+p+"/issues/{n}", f.h(f.patchIssue))
	mux.HandleFunc("GET "+p+"/issues/{n}/events", f.h(func(w http.ResponseWriter, r *http.Request) {
		n, _ := strconv.Atoi(r.PathValue("n"))
		writeJSON(w, 200, f.events[n])
	}))
	mux.HandleFunc("POST "+p+"/issues/{n}/labels", f.h(f.addLabels))
	mux.HandleFunc("PUT "+p+"/issues/{n}/labels", f.h(f.putLabels))
	mux.HandleFunc("DELETE "+p+"/issues/{n}/labels/{name}", f.h(f.delLabel))
	mux.HandleFunc("GET "+p+"/issues/{n}/comments", f.h(f.listComments))
	mux.HandleFunc("POST "+p+"/issues/{n}/comments", f.h(f.postComment))
	mux.HandleFunc("PATCH "+p+"/issues/comments/{id}", f.h(f.patchComment))
	mux.HandleFunc("GET "+p+"/labels", f.h(f.listLabels))
	mux.HandleFunc("POST "+p+"/labels", f.h(f.createLabel))
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	t.Setenv("GH_TEST_TOKEN", "tok")
	t.Setenv("FACTORY_GITHUB_CACHE_DIR", t.TempDir())
	tr, err := NewTracker("gh", trackerkit.Config{
		Adapter: trackerAdapter, URL: srv.URL, Repo: "o/r", TokenEnv: "GH_TEST_TOKEN", LabelPrefix: prefix,
		DoneState: "Done", StateMirror: map[string]string{"done": "Done"}, ScopedPrefix: []string{"risk:", "tier:"},
		Extra: map[string]any{"cache_ttl": "0s"},
	})
	if err != nil {
		t.Fatal(err)
	}
	return f, tr
}

func (f *fakeGH) h(fn func(w http.ResponseWriter, r *http.Request)) http.HandlerFunc {
	return func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.auth = r.Header.Get("Authorization")
		f.now = f.now.Add(time.Second)
		fn(w, r)
	}
}

func writeJSON(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (f *fakeGH) add(title, body string, labels ...string) *fIssue {
	f.nextNum++
	i := &fIssue{Number: f.nextNum, Title: title, Body: body, State: "open", Labels: labels, UpdatedAt: f.now}
	f.issues[i.Number] = i
	return i
}

func (i *fIssue) json() map[string]any {
	ls := []map[string]string{}
	for _, l := range i.Labels {
		ls = append(ls, map[string]string{"name": l})
	}
	m := map[string]any{"number": i.Number, "title": i.Title, "body": i.Body, "state": i.State, "labels": ls,
		"html_url": "https://example/issues/" + strconv.Itoa(i.Number), "updated_at": i.UpdatedAt}
	if len(i.Assignees) > 0 {
		m["assignee"] = map[string]string{"login": i.Assignees[0]}
	}
	if i.PR {
		m["pull_request"] = map[string]any{}
	}
	return m
}

func page[T any](r *http.Request, all []T) []T {
	pp, _ := strconv.Atoi(r.URL.Query().Get("per_page"))
	pg, _ := strconv.Atoi(r.URL.Query().Get("page"))
	if pp == 0 {
		pp = 30
	}
	if pg == 0 {
		pg = 1
	}
	lo := (pg - 1) * pp
	if lo >= len(all) {
		return []T{}
	}
	hi := min(lo+pp, len(all))
	return all[lo:hi]
}

func (f *fakeGH) issue(r *http.Request) *fIssue {
	n, _ := strconv.Atoi(r.PathValue("n"))
	return f.issues[n]
}

func (f *fakeGH) listIssues(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	var want []string
	if l := q.Get("labels"); l != "" {
		want = strings.Split(l, ",")
	}
	var since time.Time
	if s := q.Get("since"); s != "" {
		var err error
		since, err = time.Parse(time.RFC3339, s)
		if err != nil || since.Year() < 1970 {
			writeJSON(w, 422, map[string]string{"message": "The since parameter needs to be in ISO 8601 format: YYYY-MM-DDTHH:MM:SSZ"})
			return
		}
	}
	var nums []int
	for n := range f.issues {
		nums = append(nums, n)
	}
	sort.Ints(nums)
	if q.Get("sort") == "updated" {
		sort.SliceStable(nums, func(a, b int) bool { return f.issues[nums[a]].UpdatedAt.After(f.issues[nums[b]].UpdatedAt) })
	}
	out := []map[string]any{}
	for _, n := range nums {
		i := f.issues[n]
		if st := q.Get("state"); st != "all" && st != i.State {
			continue
		}
		if i.UpdatedAt.Before(since) {
			continue
		}
		ok := true
		for _, l := range want {
			found := false
			for _, x := range i.Labels {
				found = found || x == l
			}
			ok = ok && found
		}
		if ok {
			out = append(out, i.json())
		}
	}
	writeJSON(w, 200, page(r, out))
}

func (f *fakeGH) createIssue(w http.ResponseWriter, r *http.Request) {
	if f.onCreate != nil {
		f.onCreate()
	}
	var b struct {
		Title, Body string
		Labels      []string
	}
	_ = json.NewDecoder(r.Body).Decode(&b)
	i := f.add(b.Title, b.Body, b.Labels...)
	writeJSON(w, 201, i.json())
}

func (f *fakeGH) getIssue(w http.ResponseWriter, r *http.Request) {
	i := f.issue(r)
	if i == nil {
		writeJSON(w, 404, map[string]string{"message": "Not Found"})
		return
	}
	writeJSON(w, 200, i.json())
}

func (f *fakeGH) patchIssue(w http.ResponseWriter, r *http.Request) {
	i := f.issue(r)
	if i == nil {
		writeJSON(w, 404, map[string]string{"message": "Not Found"})
		return
	}
	var b map[string]any
	_ = json.NewDecoder(r.Body).Decode(&b)
	if v, ok := b["state"].(string); ok {
		i.State = v
	}
	if v, ok := b["body"].(string); ok {
		i.Body = v
	}
	if v, ok := b["assignees"].([]any); ok {
		i.Assignees = nil
		for _, x := range v {
			i.Assignees = append(i.Assignees, x.(string))
		}
	}
	i.UpdatedAt = f.now
	writeJSON(w, 200, i.json())
}

func (f *fakeGH) addLabels(w http.ResponseWriter, r *http.Request) {
	i := f.issue(r)
	if i == nil {
		writeJSON(w, 404, map[string]string{"message": "Not Found"})
		return
	}
	var b struct{ Labels []string }
	_ = json.NewDecoder(r.Body).Decode(&b)
	for _, l := range b.Labels {
		if !slices.Contains(i.Labels, l) {
			i.Labels = append(i.Labels, l)
			f.events[i.Number] = append(f.events[i.Number], ghIssueEvent{Event: "labeled", Label: ghLabel{Name: l}, CreatedAt: f.now})
		}
	}
	i.UpdatedAt = f.now
	writeJSON(w, 200, []any{})
}

func (f *fakeGH) putLabels(w http.ResponseWriter, r *http.Request) {
	i := f.issue(r)
	if i == nil {
		writeJSON(w, 404, map[string]string{"message": "Not Found"})
		return
	}
	var b struct{ Labels []string }
	_ = json.NewDecoder(r.Body).Decode(&b)
	i.Labels = b.Labels
	i.UpdatedAt = f.now
	writeJSON(w, 200, []any{})
}

func (f *fakeGH) delLabel(w http.ResponseWriter, r *http.Request) {
	i := f.issue(r)
	if i == nil {
		writeJSON(w, 404, map[string]string{"message": "Not Found"})
		return
	}
	name := r.PathValue("name")
	for k, l := range i.Labels {
		if l == name {
			i.Labels = append(i.Labels[:k], i.Labels[k+1:]...)
			writeJSON(w, 200, []any{})
			return
		}
	}
	writeJSON(w, 404, map[string]string{"message": "Label does not exist"})
}

func (f *fakeGH) listComments(w http.ResponseWriter, r *http.Request) {
	n, _ := strconv.Atoi(r.PathValue("n"))
	var since time.Time
	if s := r.URL.Query().Get("since"); s != "" {
		var err error
		since, err = time.Parse(time.RFC3339, s)
		if err != nil || since.Year() < 1970 {
			writeJSON(w, 422, map[string]string{"message": "The since parameter needs to be in ISO 8601 format: YYYY-MM-DDTHH:MM:SSZ"})
			return
		}
	}
	out := []map[string]any{}
	for _, c := range f.comments[n] {
		if c.CreatedAt.Before(since) {
			continue
		}
		out = append(out, map[string]any{"id": c.ID, "body": c.Body, "created_at": c.CreatedAt, "user": map[string]string{"login": c.User, "type": c.Type}, "author_association": map[bool]string{true: "NONE", false: "COLLABORATOR"}[strings.HasPrefix(c.User, "stranger")]})
	}
	writeJSON(w, 200, page(r, out))
}

func (f *fakeGH) addComment(n int, user, typ, body string) *fComment {
	f.nextID++
	c := &fComment{ID: f.nextID, Body: body, User: user, Type: typ, CreatedAt: f.now}
	f.comments[n] = append(f.comments[n], c)
	f.issues[n].UpdatedAt = f.now
	return c
}

func (f *fakeGH) postComment(w http.ResponseWriter, r *http.Request) {
	n, _ := strconv.Atoi(r.PathValue("n"))
	var b struct{ Body string }
	_ = json.NewDecoder(r.Body).Decode(&b)
	f.addComment(n, "factory-bot", "User", b.Body)
	writeJSON(w, 201, map[string]any{})
}

func (f *fakeGH) patchComment(w http.ResponseWriter, r *http.Request) {
	id, _ := strconv.ParseInt(r.PathValue("id"), 10, 64)
	var b struct{ Body string }
	_ = json.NewDecoder(r.Body).Decode(&b)
	for _, cs := range f.comments {
		for _, c := range cs {
			if c.ID == id {
				c.Body = b.Body
				writeJSON(w, 200, map[string]any{})
				return
			}
		}
	}
	writeJSON(w, 404, map[string]string{"message": "Not Found"})
}

func (f *fakeGH) listLabels(w http.ResponseWriter, r *http.Request) {
	var names []string
	for l := range f.labels {
		names = append(names, l)
	}
	sort.Strings(names)
	out := []map[string]string{}
	for _, n := range names {
		out = append(out, map[string]string{"name": n})
	}
	writeJSON(w, 200, page(r, out))
}

func (f *fakeGH) createLabel(w http.ResponseWriter, r *http.Request) {
	var b struct{ Name string }
	_ = json.NewDecoder(r.Body).Decode(&b)
	if f.labels[b.Name] {
		writeJSON(w, 422, map[string]string{"message": "Validation Failed"})
		return
	}
	f.labels[b.Name] = true
	f.creates++
	writeJSON(w, 201, map[string]string{"name": b.Name})
}

func eff(kind string, id int, args map[string]any) core.Effect {
	return core.Effect{Key: kind, Kind: kind, Target: core.Ref{Kind: "task", Tracker: "gh", ID: strconv.Itoa(id)}, Args: args}
}

func mustApply(t *testing.T, tr *Tracker, e core.Effect) {
	t.Helper()
	if err := tr.Apply(context.Background(), e); err != nil {
		t.Fatalf("apply %s: %v", e.Kind, err)
	}
}

func TestEnsureStagesIsIdempotent(t *testing.T) {
	f, tr := newFake(t)
	ctx := context.Background()
	f.labels["stage:todo"] = true
	for i := 0; i < 2; i++ {
		if err := tr.EnsureStages(ctx, []string{"todo", "review", "done"}); err != nil {
			t.Fatal(err)
		}
	}
	if f.creates != 2 || !f.labels["stage:review"] || !f.labels["stage:done"] {
		t.Fatalf("creates=%d labels=%v", f.creates, f.labels)
	}
	if f.auth != "Bearer tok" {
		t.Fatalf("auth header %q", f.auth)
	}
}

func TestReadTaskDerivesStageFieldsAndHumanReply(t *testing.T) {
	f, tr := newFake(t)
	i := f.add("Fix it", "body", "stage:review", "Subsystem:Harbor", "bug")
	i.Assignees = []string{"alice"}
	f.addComment(i.Number, "factory-bot", "User", "plan\n\n<!-- factory:slot:plan -->")
	f.addComment(i.Number, "dependabot", "Bot", "bot noise")
	f.addComment(i.Number, "bob", "User", "looks good")
	got, err := tr.ReadTask(context.Background(), core.TaskRef{ID: "1"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Stage != "review" || trackerkit.Assignee(got) != "alice" || got.Fields["Subsystem"] != "Harbor" || trackerkit.State(got) != "open" || got.Closed {
		t.Fatalf("facts: %+v", got)
	}
	if len(trackerkit.Comments(got)) != 3 || trackerkit.Comments(got)[0].Slot != "plan" || !trackerkit.Comments(got)[0].IsBot || !trackerkit.Comments(got)[1].IsBot || trackerkit.Comments(got)[2].IsBot {
		t.Fatalf("comments: %+v", trackerkit.Comments(got))
	}
	if !trackerkit.ReadTaskData(got).LastHumanCommentAfterBot || !trackerkit.ReadTaskData(got).BlockersClosed || !trackerkit.ReadTaskData(got).ChildrenClosed {
		t.Fatalf("flags: %+v", got)
	}
	if _, err := tr.ReadTask(context.Background(), core.TaskRef{ID: "99"}); err == nil {
		t.Fatal("missing issue must error")
	}
}

func TestStageSetSwapsLabelAndClosesOnDone(t *testing.T) {
	f, tr := newFake(t)
	i := f.add("T", "", "stage:todo", "keep")
	mustApply(t, tr, eff(core.EffectStageSet, i.Number, map[string]any{"value": "review"}))
	if !reflect.DeepEqual(i.Labels, []string{"keep", "stage:review"}) || i.State != "open" || !f.labels["stage:review"] {
		t.Fatalf("labels=%v state=%s", i.Labels, i.State)
	}
	mustApply(t, tr, eff(core.EffectStageSet, i.Number, map[string]any{"value": "done"}))
	if i.State != "closed" || !reflect.DeepEqual(i.Labels, []string{"keep", "stage:done"}) {
		t.Fatalf("labels=%v state=%s", i.Labels, i.State)
	}
}

func TestScopedLabelReplacementFieldsAndUnset(t *testing.T) {
	f, tr := newFake(t)
	i := f.add("T", "", "risk:low", "x")
	mustApply(t, tr, eff(trackerkit.EffectLabelSet, i.Number, map[string]any{"value": "risk:high"}))
	mustApply(t, tr, eff(trackerkit.EffectLabelSet, i.Number, map[string]any{"value": "risk:high"})) // no-op
	if !reflect.DeepEqual(i.Labels, []string{"x", "risk:high"}) {
		t.Fatalf("labels %v", i.Labels)
	}
	sizes := map[string]any{"XS": 50, "S": 150}
	mustApply(t, tr, eff(trackerkit.EffectFieldSet, i.Number, map[string]any{"name": "Effort", "from": 120, "sizes": sizes}))
	mustApply(t, tr, eff(trackerkit.EffectFieldSet, i.Number, map[string]any{"name": "Effort", "from": 20, "sizes": sizes}))
	got, _ := tr.ReadTask(context.Background(), core.TaskRef{ID: "1"})
	if got.Fields["Effort"] != "XS" || trackerkit.HasLabel(got, "Effort:S") {
		t.Fatalf("fields %v labels %v", got.Fields, trackerkit.Labels(got))
	}
	mustApply(t, tr, eff(trackerkit.EffectLabelUnset, i.Number, map[string]any{"value": "x"}))
	mustApply(t, tr, eff(trackerkit.EffectLabelUnset, i.Number, map[string]any{"value": "x"})) // already gone
	if got, _ = tr.ReadTask(context.Background(), core.TaskRef{ID: "1"}); trackerkit.HasLabel(got, "x") {
		t.Fatalf("labels %v", trackerkit.Labels(got))
	}
}

func TestUnscopedLabelSetUsesAdditivePost(t *testing.T) {
	f, tr := newFake(t)
	i := f.add("T", "", "stage:in-dev")
	mustApply(t, tr, eff(trackerkit.EffectLabelSet, i.Number, map[string]any{"value": "done:opus"}))
	mustApply(t, tr, eff(trackerkit.EffectLabelSet, i.Number, map[string]any{"value": "done:sonnet"}))
	got, err := tr.ReadTask(context.Background(), core.TaskRef{Tracker: "gh", ID: strconv.Itoa(i.Number)})
	if err != nil || !trackerkit.HasLabel(got, "stage:in-dev") || !trackerkit.HasLabel(got, "done:opus") || !trackerkit.HasLabel(got, "done:sonnet") {
		t.Fatalf("labels = %v, err=%v", trackerkit.Labels(got), err)
	}
}

func TestCommentUpsertUpdatesInPlaceAndPutAlwaysAppends(t *testing.T) {
	f, tr := newFake(t)
	i := f.add("T", "")
	mustApply(t, tr, eff(trackerkit.EffectCommentUpsert, i.Number, map[string]any{"slot": "status", "body": "v1"}))
	mustApply(t, tr, eff(trackerkit.EffectCommentUpsert, i.Number, map[string]any{"slot": "status", "body": "v2"}))
	mustApply(t, tr, eff(trackerkit.EffectCommentUpsert, i.Number, map[string]any{"slot": "other", "body": "o"}))
	mustApply(t, tr, eff(trackerkit.EffectCommentPut, i.Number, map[string]any{"body": "note"}))
	cs := f.comments[i.Number]
	if len(cs) != 3 || !strings.HasPrefix(cs[0].Body, "v2") || !strings.Contains(cs[0].Body, "<!-- factory:slot:status -->") {
		t.Fatalf("comments: %+v", cs)
	}
	got, _ := tr.ReadTask(context.Background(), core.TaskRef{ID: "1"})
	for _, c := range trackerkit.Comments(got) {
		if !c.IsBot {
			t.Fatalf("factory comment not recognised as bot: %+v", c)
		}
	}
	if err := tr.Apply(context.Background(), eff(trackerkit.EffectCommentUpsert, i.Number, map[string]any{"body": "x"})); err == nil {
		t.Fatal("upsert without slot must fail")
	}
}

func TestListActiveSkipsPRsClosedAndOutOfScope(t *testing.T) {
	f, tr := newFake(t)
	f.add("a", "", "Subsystem:Harbor", "stage:todo")
	f.add("b", "", "Subsystem:Other", "stage:todo")
	pr := f.add("pr", "", "Subsystem:Harbor", "stage:todo")
	pr.PR = true
	c := f.add("closed", "", "Subsystem:Harbor", "stage:todo")
	c.State = "closed"
	refs, err := tr.ListActive(context.Background(), map[string]string{"Subsystem": "Harbor"})
	if err != nil || len(refs) != 1 || refs[0].ID != "1" || refs[0].Tracker != "gh" {
		t.Fatalf("refs=%v err=%v", refs, err)
	}
}

func TestListActivePaginates(t *testing.T) {
	f, tr := newFake(t)
	for i := 0; i < 250; i++ {
		f.add("t", "", "stage:todo")
	}
	refs, err := tr.ListActive(context.Background(), nil)
	if err != nil || len(refs) != 250 {
		t.Fatalf("got %d err %v", len(refs), err)
	}
}

func TestListActiveSkipsIssuesWithoutStageLabel(t *testing.T) {
	f, tr := newFake(t)
	f.add("bug only", "", "bug")
	staged := f.add("todo", "", "stage:todo")
	refs, err := tr.ListActive(context.Background(), nil)
	if err != nil || len(refs) != 1 || refs[0].ID != strconv.Itoa(staged.Number) {
		t.Fatalf("refs=%v err=%v", refs, err)
	}
}

func TestFactoryPrefixIgnoresLessonLabel(t *testing.T) {
	f, tr := newFakePrefix(t, "factory:")
	lesson := f.add("lesson", "", trackerkit.LessonLabel)
	blocked := f.add("blocked", "", "factory:blocked")
	got, err := tr.ReadTask(context.Background(), core.TaskRef{Tracker: "gh", ID: strconv.Itoa(lesson.Number)})
	if err != nil || got.Stage != "" {
		t.Fatalf("lesson stage = %q err=%v", got.Stage, err)
	}
	refs, err := tr.ListActive(context.Background(), nil)
	if err != nil || len(refs) != 1 || refs[0].ID != strconv.Itoa(blocked.Number) {
		t.Fatalf("refs=%v err=%v", refs, err)
	}
}

func TestPollEmitsStageAndHumanCommentEvents(t *testing.T) {
	f, tr := newFake(t)
	old := f.add("old", "", "stage:todo")
	since := f.now.Add(2 * pollOverlap)
	f.now = f.now.Add(3 * pollOverlap)
	i := f.add("new", "", "stage:review")
	f.addComment(i.Number, "bob", "User", "hello")
	f.addComment(i.Number, "factory-bot", "User", "x\n<!-- factory:put -->")
	evs, err := tr.Poll(context.Background(), nil, since)
	if err != nil {
		t.Fatal(err)
	}
	kinds := map[string]int{}
	for _, e := range evs {
		kinds[e.Kind]++
		if e.Task.ID != "2" {
			t.Fatalf("event for %v (old=%d)", e.Task, old.Number)
		}
	}
	if kinds[core.EventStageChanged] != 1 || kinds[trackerkit.EventHumanComment] != 1 {
		t.Fatalf("kinds %v", kinds)
	}
}

func TestPollZeroSinceOmitsSinceAndSkipsClosed(t *testing.T) {
	f, tr := newFake(t)
	closed := f.add("closed", "", "stage:done")
	closed.State = "closed"
	open := f.add("open", "", "stage:triage")
	f.addComment(open.Number, "alice", "User", "hi")
	evs, err := tr.Poll(context.Background(), nil, time.Time{})
	if err != nil {
		t.Fatal(err)
	}
	if len(evs) != 2 {
		t.Fatalf("got %d events (%+v), want 2 for open issue only", len(evs), evs)
	}
	for _, e := range evs {
		if e.Task.ID != strconv.Itoa(open.Number) {
			t.Fatalf("unexpected event for task %s", e.Task.ID)
		}
	}
}

func TestIssueCreateLinksChildrenAndBlockers(t *testing.T) {
	f, tr := newFake(t)
	p := f.add("parent", "intro", "Subsystem:Harbor")
	args := map[string]any{"children": []any{map[string]any{"title": "child", "body": "do", "labels": []any{"x"}}}}
	mustApply(t, tr, eff(trackerkit.EffectIssueCreate, p.Number, args))
	child := f.issues[2]
	if child == nil || child.Title != "child" || !strings.Contains(child.Body, "Parent: #1") ||
		!reflect.DeepEqual(child.Labels, []string{"x", "Subsystem:Harbor"}) || !strings.Contains(p.Body, "- [ ] #2") {
		t.Fatalf("child=%+v parent=%q", child, p.Body)
	}
	got, _ := tr.ReadTask(context.Background(), core.TaskRef{ID: "1"})
	if trackerkit.ReadTaskData(got).ChildrenClosed {
		t.Fatal("child is open")
	}
	child.State = "closed"
	if got, _ = tr.ReadTask(context.Background(), core.TaskRef{ID: "1"}); !trackerkit.ReadTaskData(got).ChildrenClosed {
		t.Fatal("child closed")
	}

	mustApply(t, tr, eff(trackerkit.EffectBlockerPark, p.Number, map[string]any{"title": "creds", "reason": "need token"}))
	mustApply(t, tr, eff(trackerkit.EffectBlockerPark, p.Number, map[string]any{"title": "creds", "reason": "need token"}))
	if len(f.issues) != 3 || !strings.Contains(p.Body, "Blocked by #3") || !contains(p.Labels, "factory:blocked") {
		t.Fatalf("issues=%d body=%q labels=%v", len(f.issues), p.Body, p.Labels)
	}
	if got, _ = tr.ReadTask(context.Background(), core.TaskRef{ID: "1"}); trackerkit.ReadTaskData(got).BlockersClosed {
		t.Fatal("blocker open")
	}
}

func contains(l []string, s string) bool {
	for _, x := range l {
		if x == s {
			return true
		}
	}
	return false
}

func TestAssignAndLesson(t *testing.T) {
	f, tr := newFake(t)
	i := f.add("T", "")
	mustApply(t, tr, eff(trackerkit.EffectAssign, i.Number, map[string]any{"value": "carol"}))
	l := map[string]any{"scope": "project", "target": "AGENTS.md", "text": "run tests"}
	mustApply(t, tr, eff(trackerkit.EffectLessonRecord, i.Number, l))
	mustApply(t, tr, eff(trackerkit.EffectLessonRecord, i.Number, l))
	if i.Assignees[0] != "carol" || len(f.comments[i.Number]) != 1 || !contains(i.Labels, "factory:lesson") {
		t.Fatalf("assignees=%v comments=%d labels=%v", i.Assignees, len(f.comments[i.Number]), i.Labels)
	}
}

func TestErrorsAndPlugin(t *testing.T) {
	_, tr := newFake(t)
	if err := tr.Apply(context.Background(), eff("bogus", 1, nil)); err == nil {
		t.Fatal("unsupported effect must error")
	}
	if _, err := NewTracker("x", trackerkit.Config{Adapter: trackerAdapter}); err == nil {
		t.Fatal("repo required")
	}
	r := core.NewRegistry()
	if err := r.Register(Plugin()); err != nil || !r.HasTracker("github-issues") {
		t.Fatalf("register: %v", err)
	}
}

func TestCreateTaskOpensIssueWithStageAndFieldLabels(t *testing.T) {
	f, tr := newFake(t)
	ctx := context.Background()
	var _ core.TaskCreator = tr
	if _, err := tr.CreateTask(ctx, core.NewTaskSpec{Body: "x"}); err == nil {
		t.Fatal("expected error for empty title")
	}
	if len(f.issues) != 0 {
		t.Fatalf("empty title must not create an issue: %v", f.issues)
	}
	ref, err := tr.CreateTask(ctx, core.NewTaskSpec{
		Title: "Root", Body: "do it", Stage: "todo", Labels: []string{"bug"},
		Fields: map[string]string{"Subsystem": "Harbor", "Area": "core"},
	})
	if err != nil {
		t.Fatal(err)
	}
	if ref != (core.TaskRef{Tracker: "gh", ID: "1"}) {
		t.Fatalf("ref = %+v", ref)
	}
	if got, want := f.issues[1].Labels, []string{"bug", "stage:todo", "Area:core", "Subsystem:Harbor"}; !reflect.DeepEqual(got, want) {
		t.Fatalf("labels = %v, want %v", got, want)
	}
	got, err := tr.ReadTask(ctx, ref)
	if err != nil {
		t.Fatal(err)
	}
	if got.Title != "Root" || trackerkit.Body(got) != "do it" || got.Stage != "todo" || got.Closed || got.Fields["Subsystem"] != "Harbor" || got.Fields["Area"] != "core" {
		t.Fatalf("facts: %+v", got)
	}
	if refs, _ := tr.ListActive(ctx, map[string]string{"Subsystem": "Harbor"}); len(refs) != 1 || refs[0].ID != "1" {
		t.Fatalf("active = %v", refs)
	}
}

func TestTrackerKittest(t *testing.T) {
	opts := kittest.Options{
		TrackerName:       "gh",
		TaskID:            "1",
		SecondTaskID:      "2",
		NoHistory:         true,
		NoStateMirror:     true,
		IgnoreExtraLabels: true,
		MarkerInBody:      true,
		GeneratedIDs:      true,
		Now:               func() time.Time { return time.Now().UTC() },
	}
	kittest.RunWithOptions(t, opts, func(t *testing.T) kittest.Harness {
		f, tr := newFake(t)
		f.mu.Lock()
		f.now = time.Now().UTC()
		f.mu.Unlock()
		return kittest.Harness{
			Tracker: tr,
			Put: func(tk *trackerkit.Task) {
				f.mu.Lock()
				defer f.mu.Unlock()
				f.now = f.now.Add(time.Second)
				n, _ := strconv.Atoi(tk.ID)
				if n <= 0 {
					n = f.nextNum + 1
				}
				if n > f.nextNum {
					f.nextNum = n
				}
				var labels []string
				if tk.Stage != "" {
					labels = append(labels, "stage:"+tk.Stage)
				}
				for k, v := range tk.Fields {
					labels = append(labels, k+":"+v)
				}
				labels = append(labels, tk.Labels...)
				f.issues[n] = &fIssue{Number: n, Title: tk.Title, Body: tk.Body, State: "open", Labels: labels, UpdatedAt: f.now}
			},
			Edit: func(id string, fn func(*trackerkit.Task)) {
				f.mu.Lock()
				defer f.mu.Unlock()
				f.now = f.now.Add(time.Second)
				n, _ := strconv.Atoi(id)
				is := f.issues[n]
				tk := &trackerkit.Task{ID: id, Title: is.Title, Body: is.Body}
				for _, c := range f.comments[n] {
					tk.Comments = append(tk.Comments, trackerkit.Comment{ID: strconv.FormatInt(c.ID, 10), Author: c.User, Body: c.Body, CreatedAt: c.CreatedAt})
				}
				oldLen := len(tk.Comments)
				fn(tk)
				for _, c := range tk.Comments[oldLen:] {
					f.addComment(n, c.Author, "User", c.Body)
				}
				is.UpdatedAt = f.now
			},
			StageLess: func() []string {
				f.mu.Lock()
				defer f.mu.Unlock()
				var out []string
				for n, i := range f.issues {
					if i.State != "closed" && !slices.ContainsFunc(i.Labels, func(l string) bool { return strings.HasPrefix(l, "stage:") }) {
						out = append(out, strconv.Itoa(n))
					}
				}
				sort.Strings(out)
				return out
			},
		}
	})
}

func TestCreateChildrenIsIdempotentAndEscapesIDs(t *testing.T) {
	f, tr := newFake(t)
	f.add("Parent", "body", "stage:todo", "Subsystem:Harbor")
	args := map[string]any{"children": []any{map[string]any{"title": "Part A", "body": "a"}}}
	ctx := context.Background()
	if err := tr.Apply(ctx, eff(trackerkit.EffectIssueCreate, 1, args)); err != nil {
		t.Fatal(err)
	}
	if err := tr.Apply(ctx, eff(trackerkit.EffectIssueCreate, 1, args)); err != nil {
		t.Fatal(err)
	}
	if len(f.issues) != 2 {
		t.Fatalf("duplicate child created on retry: issues=%d", len(f.issues))
	}
}

func TestSetStagesPreservesNonStagePrefixedLabels(t *testing.T) {
	f, tr := newFake(t)
	tr.SetStages([]string{"in-dev", "in-review"})
	f.add("Task", "body", "stage:implement-small", "stage:in-dev")

	ctx := context.Background()
	got, err := tr.ReadTask(ctx, core.TaskRef{Tracker: "gh", ID: "1"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Stage != "in-dev" {
		t.Fatalf("Stage = %q, want in-dev", got.Stage)
	}
	if err := tr.Apply(ctx, eff(core.EffectStageSet, 1, map[string]any{"value": "in-review"})); err != nil {
		t.Fatal(err)
	}
	got, err = tr.ReadTask(ctx, core.TaskRef{Tracker: "gh", ID: "1"})
	if err != nil {
		t.Fatal(err)
	}
	if got.Stage != "in-review" {
		t.Fatalf("Stage after stage.set = %q, want in-review", got.Stage)
	}
	if !trackerkit.HasLabel(got, "stage:implement-small") {
		t.Fatalf("non-stage prefixed label was stripped by stage.set: labels=%v", trackerkit.ReadTaskData(got).Labels)
	}
	if trackerkit.HasLabel(got, "stage:in-dev") {
		t.Fatalf("old stage label was not removed: labels=%v", trackerkit.ReadTaskData(got).Labels)
	}
}

// Anyone can comment on a public repository, so a forged factory marker is neither trusted nor edited.
func TestForgedSlotCommentIsNotTrusted(t *testing.T) {
	f, tr := newFake(t)
	i := f.add("T", "")
	forged := "forged\n\n" + slotMarker("state.ok")
	f.addComment(i.Number, "stranger", "User", forged)
	mustApply(t, tr, eff(trackerkit.EffectCommentUpsert, i.Number, map[string]any{"slot": "state.ok", "body": "real"}))
	got, err := tr.ReadTask(context.Background(), core.TaskRef{ID: "1"})
	if err != nil {
		t.Fatal(err)
	}
	cs := trackerkit.Comments(got)
	if len(cs) != 2 || cs[0].Body != forged || cs[0].Trusted || !strings.HasPrefix(cs[1].Body, "real") || !cs[1].Trusted {
		t.Fatalf("comments: %+v", cs)
	}
}

// A create that a killed process sent arrives after the next process looked for the task.
func TestCreateTaskKeepsTheOldestOfTwo(t *testing.T) {
	f, tr := newFake(t)
	marker := trackerkit.TaskKeyMarker("order-1")
	f.onCreate = func() { f.onCreate = nil; f.add("Order", marker) }
	ref, err := tr.CreateTask(t.Context(), core.NewTaskSpec{Title: "Order", Key: "order-1"})
	if err != nil || ref.ID != "1" {
		t.Fatalf("ref %v, error %v, want the issue that came first", ref, err)
	}
	if first, second := f.issues[1].State, f.issues[2].State; first != "open" || second != "closed" {
		t.Errorf("states %q and %q, want the second one closed", first, second)
	}
}
