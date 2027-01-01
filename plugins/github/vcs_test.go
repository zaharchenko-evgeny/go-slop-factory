package github

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs/kittest"
)

type fPR struct {
	Number    int
	Branch    string
	Base      string
	Head      string
	State     string
	Merged    bool
	Mergeable *bool
	MState    string
	Files     []string
	Reviews   []map[string]any
	Labels    []string
}

type fakeGHVCS struct {
	mu       sync.Mutex
	prs      []*fPR
	heads    map[string]string
	runs     []map[string]string
	statuses string
	nStatus  int
	calls    []string
	bodies   map[string]map[string]any
	auth     string
	repo     map[string]any
	// repoStatus makes GET /repos/o/r fail, which models repo settings we cannot read.
	repoStatus int
}

func newFakeVCS(t *testing.T) (*fakeGHVCS, *VCS) {
	f := &fakeGHVCS{heads: map[string]string{}, bodies: map[string]map[string]any{}}
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		f.auth = r.Header.Get("Authorization")
		f.calls = append(f.calls, r.Method+" "+r.URL.Path)
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.bodies[r.Method+" "+r.URL.Path] = body
		f.route(w, r, body)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	t.Setenv("GH_VCS_TOKEN", "tok")
	t.Setenv("FACTORY_GITHUB_CACHE_DIR", t.TempDir())
	v, err := NewVCS("gh", vcs.Config{Adapter: vcsAdapter, URL: srv.URL, TokenEnv: "GH_VCS_TOKEN", Extra: map[string]any{"cache_ttl": "0s"}})
	if err != nil {
		t.Fatal(err)
	}
	return f, v
}

func jw(w http.ResponseWriter, code int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	_ = json.NewEncoder(w).Encode(v)
}

func (p *fPR) json() map[string]any {
	m := map[string]any{"number": p.Number, "state": p.State, "html_url": "https://gh/pr/" + string(rune('0'+p.Number)),
		"user": map[string]string{"login": "factory"}, "head": map[string]string{"sha": p.Head}, "base": map[string]string{"ref": p.Base},
		"mergeable_state": p.MState}
	if p.Mergeable != nil {
		m["mergeable"] = *p.Mergeable
	}
	if p.Merged {
		m["merged_at"] = time.Now().UTC()
	}
	return m
}

func (f *fakeGHVCS) pr(path string) *fPR {
	parts := strings.Split(strings.TrimPrefix(path, "/repos/o/r/"), "/")
	for _, p := range f.prs {
		if (parts[0] == "pulls" || parts[0] == "issues") && len(parts) > 1 && parts[1] == string(rune('0'+p.Number)) {
			return p
		}
	}
	return nil
}

func (f *fakeGHVCS) route(w http.ResponseWriter, r *http.Request, body map[string]any) {
	p, q := r.URL.Path, r.URL.Query()
	switch {
	case r.Method == "GET" && p == "/repos/o/r/pulls":
		want := strings.TrimPrefix(q.Get("head"), "o:")
		out := []map[string]any{}
		for _, pr := range f.prs {
			if pr.Branch == want && (q.Get("state") == "all" || q.Get("state") == pr.State) {
				out = append(out, pr.json())
			}
		}
		jw(w, 200, out)
	case r.Method == "POST" && p == "/repos/o/r/pulls":
		branch := body["head"].(string)
		head := f.heads[branch]
		if head == "" {
			head = "sha1"
		}
		f.prs = append(f.prs, &fPR{Number: len(f.prs) + 1, Branch: branch, Base: body["base"].(string), Head: head, State: "open"})
		jw(w, 201, map[string]any{})
	case r.Method == "GET" && p == "/repos/o/r" && f.repoStatus != 0:
		jw(w, f.repoStatus, map[string]string{"message": "nope"})
	case r.Method == "GET" && p == "/repos/o/r":
		out := map[string]any{"default_branch": "trunk"}
		for k, val := range f.repo {
			out[k] = val
		}
		jw(w, 200, out)
	case r.Method == "GET" && p == "/user":
		jw(w, 200, map[string]string{"login": "factory", "type": "User"})
	case r.Method == "GET" && strings.HasSuffix(p, "/reviews"):
		for _, rv := range f.pr(p).Reviews {
			if rv["author_association"] == nil {
				rv["author_association"] = "MEMBER"
			}
		}
		jw(w, 200, f.pr(p).Reviews)
	case r.Method == "POST" && strings.HasSuffix(p, "/reviews"):
		pr := f.pr(p)
		pr.Reviews = append(pr.Reviews, map[string]any{"id": len(pr.Reviews) + 1, "body": body["body"], "state": "COMMENTED", "commit_id": body["commit_id"],
			"user": map[string]string{"login": "factory", "type": "User"}, "submitted_at": time.Now().UTC()})
		jw(w, 200, map[string]any{})
	case r.Method == "GET" && strings.HasSuffix(p, "/files"):
		out := []map[string]string{}
		for _, fl := range f.pr(p).Files {
			out = append(out, map[string]string{"filename": fl})
		}
		jw(w, 200, out)
	case r.Method == "GET" && strings.HasSuffix(p, "/check-runs"):
		jw(w, 200, map[string]any{"total_count": len(f.runs), "check_runs": f.runs})
	case r.Method == "GET" && strings.HasSuffix(p, "/status"):
		jw(w, 200, map[string]any{"state": f.statuses, "total_count": f.nStatus})
	case r.Method == "GET" && strings.HasPrefix(p, "/repos/o/r/pulls/"):
		jw(w, 200, f.pr(p).json())
	case r.Method == "GET" && strings.HasPrefix(p, "/repos/o/r/issues/"):
		ls := []map[string]string{}
		for _, l := range f.pr(p).Labels {
			ls = append(ls, map[string]string{"name": l})
		}
		jw(w, 200, map[string]any{"labels": ls})
	case r.Method == "PUT" && strings.HasSuffix(p, "/labels"):
		pr := f.pr(p)
		pr.Labels = nil
		for _, l := range body["labels"].([]any) {
			pr.Labels = append(pr.Labels, l.(string))
		}
		jw(w, 200, []any{})
	case r.Method == "POST" && strings.HasSuffix(p, "/labels"):
		pr := f.pr(p)
		for _, l := range body["labels"].([]any) {
			name := l.(string)
			found := false
			for _, x := range pr.Labels {
				found = found || x == name
			}
			if !found {
				pr.Labels = append(pr.Labels, name)
			}
		}
		jw(w, 200, []any{})
	case r.Method == "DELETE" && strings.Contains(p, "/labels/"):
		pr := f.pr(p)
		_, name, _ := strings.Cut(p, "/labels/")
		out := pr.Labels[:0]
		for _, l := range pr.Labels {
			if l != name {
				out = append(out, l)
			}
		}
		pr.Labels = out
		w.WriteHeader(204)
	case r.Method == "PUT" && strings.HasSuffix(p, "/merge"):
		pr := f.pr(p)
		if body["sha"] != pr.Head {
			jw(w, 409, map[string]string{"message": "Head branch was modified"})
			return
		}
		pr.State, pr.Merged = "closed", true
		jw(w, 200, map[string]any{"merged": true})
	case r.Method == "PUT" && strings.HasSuffix(p, "/update-branch"):
		jw(w, 202, map[string]string{"message": "Updating pull request branch."})
	case r.Method == "POST" && strings.HasSuffix(p, "/requested_reviewers"):
		jw(w, 201, map[string]any{})
	default:
		jw(w, 404, map[string]string{"message": "not found " + p})
	}
}

func (f *fakeGHVCS) called(s string) int {
	n := 0
	for _, c := range f.calls {
		if c == s {
			n++
		}
	}
	return n
}

var repoSpec = core.RepoSpec{Name: "o/r", URL: "https://github.com/o/r.git"}

func target(branch string) core.Ref { return vcs.PRTarget("", "o/r", branch) }

func (f *fakeGHVCS) add(branch, head string) *fPR {
	p := &fPR{Number: len(f.prs) + 1, Branch: branch, Base: "main", Head: head, State: "open", Files: []string{"main.go"}}
	f.prs = append(f.prs, p)
	return p
}

func TestReadPRReturnsNilWithoutPR(t *testing.T) {
	_, v := newFakeVCS(t)
	pr, err := v.ReadPR(context.Background(), repoSpec, "feat")
	if err != nil || pr != nil {
		t.Fatalf("pr=%v err=%v", pr, err)
	}
}

func TestReadPRFactsFromReviewMarkersAndFiles(t *testing.T) {
	f, v := newFakeVCS(t)
	p := f.add("feat", "h2")
	f.runs = []map[string]string{{"status": "completed", "conclusion": "success"}}
	p.Reviews = []map[string]any{
		{"id": 1, "body": "ok\n" + marker("correctness", "h1", "approve", ""), "state": "COMMENTED", "commit_id": "h2", "user": map[string]string{"login": "factory", "type": "User"}},
		{"id": 2, "body": "ok\n" + marker("security", "h2", "approve", ""), "state": "COMMENTED", "commit_id": "h2", "user": map[string]string{"login": "factory", "type": "User"}},
		{"id": 3, "body": "", "state": "PENDING", "commit_id": "h2", "user": map[string]string{"login": "x", "type": "User"}},
	}
	pr, err := v.ReadPR(context.Background(), repoSpec, "feat")
	if err != nil {
		t.Fatal(err)
	}
	if pr.Number != 1 || pr.Head != "h2" || pr.Base != "main" || pr.CI != "green" || !pr.ApprovedAtHead || pr.ChangesRequestedAtHead ||
		!pr.ProductChanged || pr.Merged || len(pr.Reviews) != 2 || pr.Reviews[0].Focus != "correctness" || pr.Reviews[0].Head != "h1" || !pr.Reviews[0].IsBot {
		t.Fatalf("facts %+v", pr)
	}
	if f.auth != "Bearer tok" {
		t.Fatalf("auth %q", f.auth)
	}
	p.Reviews = append(p.Reviews, map[string]any{"id": 4, "body": marker("perf", "h2", "request_changes", ""), "state": "COMMENTED", "commit_id": "h2", "user": map[string]string{"login": "factory", "type": "User"}})
	if pr, _ = v.ReadPR(context.Background(), repoSpec, "feat"); pr.ApprovedAtHead || !pr.ChangesRequestedAtHead {
		t.Fatalf("facts %+v", pr)
	}
}

func TestReadPRHumanNativeReviewStates(t *testing.T) {
	f, v := newFakeVCS(t)
	p := f.add("feat", "h1")
	p.Reviews = []map[string]any{{"id": 1, "body": "lgtm", "state": "APPROVED", "commit_id": "h1", "user": map[string]string{"login": "alice", "type": "User"}}}
	pr, _ := v.ReadPR(context.Background(), repoSpec, "feat")
	if !pr.ApprovedAtHead || pr.Reviews[0].IsBot || pr.Reviews[0].Author != "alice" {
		t.Fatalf("facts %+v", pr)
	}
	p.Reviews[0]["commit_id"] = "old"
	if pr, _ = v.ReadPR(context.Background(), repoSpec, "feat"); pr.ApprovedAtHead {
		t.Fatal("stale approval counted")
	}
}

func TestCIDerivation(t *testing.T) {
	f, v := newFakeVCS(t)
	f.add("feat", "h")
	cases := []struct {
		runs     []map[string]string
		status   string
		nStatus  int
		want     string
		scenario string
	}{
		{nil, "", 0, "none", "nothing"},
		{[]map[string]string{{"status": "completed", "conclusion": "success"}, {"status": "completed", "conclusion": "skipped"}}, "", 0, "green", "all ok"},
		{[]map[string]string{{"status": "completed", "conclusion": "success"}, {"status": "in_progress"}}, "", 0, "pending", "running"},
		{[]map[string]string{{"status": "completed", "conclusion": "failure"}, {"status": "queued"}}, "", 0, "red", "failed beats pending"},
		{nil, "success", 1, "green", "status only"},
		{nil, "failure", 1, "red", "status failure"},
		{[]map[string]string{{"status": "completed", "conclusion": "success"}}, "pending", 1, "pending", "status pending"},
	}
	for _, c := range cases {
		f.runs, f.statuses, f.nStatus = c.runs, c.status, c.nStatus
		pr, err := v.ReadPR(context.Background(), repoSpec, "feat")
		if err != nil || pr.CI != c.want {
			t.Fatalf("%s: ci=%v err=%v want %s", c.scenario, pr, err, c.want)
		}
	}
}

func TestMergeFallsBackToTheRepoAllowedMethod(t *testing.T) {
	f, v := newFakeVCS(t)
	f.add("feat", "h1")
	f.repo = map[string]any{"allow_merge_commit": false, "allow_squash_merge": false, "allow_rebase_merge": true}
	eff := core.Effect{Key: "k", Kind: vcs.EffectMerge, Target: target("feat"), Expect: map[string]any{"head": "h1"}}
	if err := v.Apply(context.Background(), eff); err != nil {
		t.Fatal(err)
	}
	if b := f.bodies["PUT /repos/o/r/pulls/1/merge"]; b["merge_method"] != "rebase" {
		t.Fatalf("merge_method = %v, want rebase", b["merge_method"])
	}
}

func TestMergeKeepsDefaultWhenRepoIsUnreadable(t *testing.T) {
	f, v := newFakeVCS(t)
	f.add("feat", "h1")
	f.repoStatus = 500
	eff := core.Effect{Key: "k", Kind: vcs.EffectMerge, Target: target("feat"), Expect: map[string]any{"head": "h1"}}
	if err := v.Apply(context.Background(), eff); err != nil {
		t.Fatal(err)
	}
	if b := f.bodies["PUT /repos/o/r/pulls/1/merge"]; b["merge_method"] != "merge" {
		t.Fatalf("merge_method = %v, want merge", b["merge_method"])
	}
	if !strings.Contains(strings.Join(f.calls, ","), "GET /repos/o/r") {
		t.Fatal("repo settings were never read, so the fallback path is untested")
	}
}

func TestMergeExplicitMethodWins(t *testing.T) {
	f, v := newFakeVCS(t)
	f.add("feat", "h1")
	f.repo = map[string]any{"allow_merge_commit": true}
	eff := core.Effect{Key: "k", Kind: vcs.EffectMerge, Target: target("feat"), Expect: map[string]any{"head": "h1"},
		Args: map[string]any{"method": "squash"}}
	if err := v.Apply(context.Background(), eff); err != nil {
		t.Fatal(err)
	}
	if b := f.bodies["PUT /repos/o/r/pulls/1/merge"]; b["merge_method"] != "squash" {
		t.Fatalf("merge_method = %v, want squash", b["merge_method"])
	}
}

func TestReadPRMergeabilityAndMergedAndFactoryOnlyFiles(t *testing.T) {
	f, v := newFakeVCS(t)
	p := f.add("feat", "h")
	no := false
	p.Mergeable, p.MState = &no, "dirty"
	pr, _ := v.ReadPR(context.Background(), repoSpec, "feat")
	if !pr.Conflicting || pr.Behind {
		t.Fatalf("%+v", pr)
	}
	yes := true
	p.Mergeable, p.MState = &yes, "behind"
	if pr, _ = v.ReadPR(context.Background(), repoSpec, "feat"); pr.Conflicting || !pr.Behind {
		t.Fatalf("%+v", pr)
	}
	p.Files = []string{".factory/x.md"}
	if pr, _ = v.ReadPR(context.Background(), repoSpec, "feat"); pr.ProductChanged {
		t.Fatal("factory-only files")
	}
	p.State, p.Merged = "closed", true
	if pr, _ = v.ReadPR(context.Background(), repoSpec, "feat"); !pr.Merged {
		t.Fatalf("%+v", pr)
	}
	if _, err := v.ReadPR(context.Background(), core.RepoSpec{Name: "bad"}, "x"); err == nil {
		t.Fatal("repo slug required")
	}
}

func TestPROpenIsIdempotentAndDefaultsBase(t *testing.T) {
	f, v := newFakeVCS(t)
	eff := core.Effect{Key: "k", Kind: vcs.EffectPROpen, Target: target("feat"), Args: map[string]any{"title": "T", "body": "B"}}
	for i := 0; i < 2; i++ {
		if err := v.Apply(context.Background(), eff); err != nil {
			t.Fatal(err)
		}
	}
	if len(f.prs) != 1 || f.prs[0].Base != "trunk" || f.called("POST /repos/o/r/pulls") != 1 {
		t.Fatalf("prs=%+v calls=%v", f.prs, f.calls)
	}
	b := f.bodies["POST /repos/o/r/pulls"]
	if b["title"] != "T" || b["head"] != "feat" || b["body"] != "B" {
		t.Fatalf("body %v", b)
	}
}

func TestReviewPutDedupesAtHeadAndFocusAndChecksHead(t *testing.T) {
	f, v := newFakeVCS(t)
	f.add("feat", "h1")
	put := func(focus, head string) error {
		return v.Apply(context.Background(), core.Effect{Key: "k", Kind: vcs.EffectReviewPut, Target: target("feat"),
			Args: map[string]any{"focus": focus, "verdict": "approve", "body": "fine"}, Expect: map[string]any{"head": head}})
	}
	for i := 0; i < 2; i++ {
		if err := put("correctness", "h1"); err != nil {
			t.Fatal(err)
		}
	}
	if err := put("security", "h1"); err != nil {
		t.Fatal(err)
	}
	if n := f.called("POST /repos/o/r/pulls/1/reviews"); n != 2 {
		t.Fatalf("review posts = %d", n)
	}
	b := f.bodies["POST /repos/o/r/pulls/1/reviews"]
	if b["event"] != "COMMENT" || b["commit_id"] != "h1" || !strings.Contains(b["body"].(string), "<!-- factory:review focus=security head=h1 verdict=approve -->") {
		t.Fatalf("body %v", b)
	}
	var pe *core.PreconditionError
	if err := put("x", "stale"); !errors.As(err, &pe) {
		t.Fatalf("want precondition, got %v", err)
	}
	f.prs[0].Head = "h2" // new push: same focus is allowed again
	if err := put("correctness", "h2"); err != nil {
		t.Fatal(err)
	}
	if n := f.called("POST /repos/o/r/pulls/1/reviews"); n != 3 {
		t.Fatalf("review posts = %d", n)
	}
}

func TestMergeUsesExpectedShaAndMergeMethod(t *testing.T) {
	f, v := newFakeVCS(t)
	f.add("feat", "h1")
	eff := core.Effect{Key: "k", Kind: vcs.EffectMerge, Target: target("feat"), Expect: map[string]any{"head": "h1"}}
	if err := v.Apply(context.Background(), core.Effect{Key: "k", Kind: vcs.EffectMerge, Target: target("feat")}); err == nil {
		t.Fatal("expect.head required")
	}
	var pe *core.PreconditionError
	stale := eff
	stale.Expect = map[string]any{"head": "old"}
	if err := v.Apply(context.Background(), stale); !errors.As(err, &pe) || f.called("PUT /repos/o/r/pulls/1/merge") != 0 {
		t.Fatalf("err=%v", err)
	}
	if err := v.Apply(context.Background(), eff); err != nil {
		t.Fatal(err)
	}
	b := f.bodies["PUT /repos/o/r/pulls/1/merge"]
	if b["sha"] != "h1" || b["merge_method"] != "merge" || !f.prs[0].Merged {
		t.Fatalf("body %v", b)
	}
	if err := v.Apply(context.Background(), eff); err == nil {
		t.Fatal("no open PR left")
	}
}

func TestBranchUpdateReviewersAndMirrorStage(t *testing.T) {
	f, v := newFakeVCS(t)
	p := f.add("feat", "h1")
	p.Labels = []string{"keep", "stage:old"}
	ctx := context.Background()
	if err := v.Apply(ctx, core.Effect{Kind: vcs.EffectBranchUpdate, Target: target("feat"), Expect: map[string]any{"head": "h1"}}); err != nil {
		t.Fatal(err)
	}
	if b := f.bodies["PUT /repos/o/r/pulls/1/update-branch"]; b["expected_head_sha"] != "h1" {
		t.Fatalf("body %v", b)
	}
	var pe *core.PreconditionError
	if err := v.Apply(ctx, core.Effect{Kind: vcs.EffectBranchUpdate, Target: target("feat"), Expect: map[string]any{"head": "zzz"}}); !errors.As(err, &pe) {
		t.Fatalf("err %v", err)
	}
	if err := v.Apply(ctx, core.Effect{Kind: vcs.EffectPRRequestReviewers, Target: target("feat"), Args: map[string]any{"reviewers": []any{"alice", "bob"}}}); err != nil {
		t.Fatal(err)
	}
	if rs := f.bodies["POST /repos/o/r/pulls/1/requested_reviewers"]["reviewers"].([]any); len(rs) != 2 {
		t.Fatalf("reviewers %v", rs)
	}
	if err := v.Apply(ctx, core.Effect{Kind: vcs.EffectPRRequestReviewers, Target: target("feat")}); err == nil {
		t.Fatal("reviewers required")
	}
	for i := 0; i < 2; i++ {
		if err := v.Apply(ctx, core.Effect{Kind: vcs.EffectPRMirrorStage, Target: target("feat"), Args: map[string]any{"value": "in-review"}}); err != nil {
			t.Fatal(err)
		}
	}
	if strings.Join(p.Labels, ",") != "keep,stage:in-review" ||
		f.called("DELETE /repos/o/r/issues/1/labels/stage:old") != 1 ||
		f.called("POST /repos/o/r/issues/1/labels") != 1 {
		t.Fatalf("labels %v calls %v", p.Labels, f.calls)
	}
}

func TestApplyErrors(t *testing.T) {
	_, v := newFakeVCS(t)
	ctx := context.Background()
	for _, e := range []core.Effect{
		{Kind: "bogus", Target: target("feat")},
		{Kind: vcs.EffectMerge, Target: vcs.PRTarget("", "norepo", "b")},
		{Kind: vcs.EffectMerge, Target: vcs.PRTarget("", "o/r", "")},
		{Kind: vcs.EffectReviewPut, Target: target("none")},
	} {
		if err := v.Apply(ctx, e); err == nil {
			t.Fatalf("%+v: want error", e)
		}
	}
	r := core.NewRegistry()
	if err := r.Register(Plugin()); err != nil || !vcs.HasAdapter(r, "github") {
		t.Fatalf("register: %v", err)
	}
}

func TestPushBranchRunsRealGitPush(t *testing.T) {
	dir := t.TempDir()
	git := func(wd string, args ...string) string {
		cmd := exec.Command("git", args...)
		cmd.Dir = wd
		cmd.Env = append(os.Environ(), "GIT_AUTHOR_NAME=t", "GIT_AUTHOR_EMAIL=t@t", "GIT_COMMITTER_NAME=t", "GIT_COMMITTER_EMAIL=t@t", "GIT_CONFIG_GLOBAL=/dev/null")
		out, err := cmd.CombinedOutput()
		if err != nil {
			t.Fatalf("git %v: %v\n%s", args, err, out)
		}
		return strings.TrimSpace(string(out))
	}
	git(dir, "init", "--bare", "-b", "main", "origin.git")
	work := filepath.Join(dir, "work")
	git(dir, "clone", "origin.git", work)
	git(work, "checkout", "-b", "feat")
	_ = os.WriteFile(filepath.Join(work, "a"), []byte("x"), 0o644)
	git(work, "add", ".")
	git(work, "commit", "-m", "x")
	_, v := newFakeVCS(t)
	sha, err := v.PushBranch(context.Background(), work, "feat")
	if err != nil {
		t.Fatal(err)
	}
	if got := git(filepath.Join(dir, "origin.git"), "rev-parse", "refs/heads/feat"); got != sha {
		t.Fatalf("origin=%s returned=%s", got, sha)
	}
	if _, err := v.PushBranch(context.Background(), work, "missing"); err == nil {
		t.Fatal("want error")
	}
}

// pollServer serves fixed pulls, reviews and workflow runs pages, timed relative to t0.
func pollServer(t *testing.T, t0 time.Time) (*httptest.Server, *[]string) {
	at := func(d time.Duration) string { return t0.Add(d).Format(time.RFC3339) }
	pr := func(n int, state string, draft bool, created, updated time.Duration, merged *time.Duration, branch, sha string, labels ...string) map[string]any {
		ls := []map[string]string{}
		for _, l := range labels {
			ls = append(ls, map[string]string{"name": l})
		}
		m := map[string]any{"number": n, "state": state, "draft": draft, "created_at": at(created), "updated_at": at(updated),
			"user": map[string]string{"login": "author"}, "head": map[string]string{"ref": branch, "sha": sha}, "labels": ls}
		if merged != nil {
			m["merged_at"] = at(*merged)
		}
		return m
	}
	review := func(id int, state, user, sha string, submitted time.Duration) map[string]any {
		return map[string]any{"id": id, "state": state, "commit_id": sha, "user": map[string]string{"login": user}, "submitted_at": at(submitted),
			"author_association": map[bool]string{true: "NONE", false: "MEMBER"}[user == "stranger"]}
	}
	mergedAt := time.Minute
	pages := map[string]any{
		"/repos/o/r/pulls": []map[string]any{
			pr(1, "open", false, time.Minute, 5*time.Minute, nil, "feat-1", "sha1", "bug"),
			pr(2, "open", true, -time.Hour, 2*time.Minute, nil, "feat-2", "sha2"),
			pr(3, "closed", false, -2*time.Hour, time.Minute, &mergedAt, "feat-3", "sha3"),
			pr(4, "open", false, -2*time.Hour, -time.Minute, nil, "feat-4", "sha4"),
		},
		"/repos/o/r/pulls/1/reviews": []map[string]any{
			review(11, "APPROVED", "alice", "sha1", 3*time.Minute),
			review(12, "COMMENTED", "bob", "sha1", 4*time.Minute),
			review(13, "APPROVED", "stranger", "sha1", 4*time.Minute),
		},
		"/repos/o/r/pulls/2/reviews": []map[string]any{
			review(21, "CHANGES_REQUESTED", "carol", "sha2", time.Minute),
			review(22, "APPROVED", "dave", "sha2", -10*time.Minute),
		},
		"/repos/o/r/actions/runs": map[string]any{"workflow_runs": []map[string]any{
			{"id": 10, "name": "CI", "conclusion": "failure", "head_branch": "feat-2", "head_sha": "sha2", "updated_at": at(time.Minute)},
			{"id": 11, "name": "CI", "conclusion": "success", "head_branch": "feat-1", "head_sha": "sha1", "updated_at": at(time.Minute)},
			{"id": 12, "name": "Nightly", "conclusion": "timed_out", "head_branch": "main", "head_sha": "sha0", "updated_at": at(-time.Hour)},
		}},
	}
	var mu sync.Mutex
	var calls []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		calls = append(calls, r.URL.Path+"?"+r.URL.RawQuery)
		mu.Unlock()
		page, ok := pages[r.URL.Path]
		if !ok && strings.HasSuffix(r.URL.Path, "/reviews") {
			page, ok = []any{}, true
		}
		if !ok {
			jw(w, 404, map[string]string{"message": "not found"})
			return
		}
		jw(w, 200, page)
	}))
	t.Cleanup(srv.Close)
	return srv, &calls
}

func TestPollEventsEmitsPRReviewAndCIEvents(t *testing.T) {
	t.Setenv("FACTORY_GITHUB_CACHE_DIR", t.TempDir())
	t0 := time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC)
	srv, calls := pollServer(t, t0)
	v, err := NewVCS("gh", vcs.Config{Adapter: vcsAdapter, URL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	events, err := v.PollEvents(context.Background(), repoSpec, t0)
	if err != nil {
		t.Fatal(err)
	}
	type got struct {
		Kind string
		Data map[string]any
	}
	var gotEvents []got
	keys := map[string]bool{}
	for _, ev := range events {
		gotEvents = append(gotEvents, got{ev.Kind, ev.Data})
		if ev.Key == "" || keys[ev.Key] {
			t.Errorf("event %s has an empty or duplicate key %q", ev.Kind, ev.Key)
		}
		keys[ev.Key] = true
	}
	want := []got{
		{vcs.EventPROpened, map[string]any{"repo": "o/r", "pr_number": 1, "branch": "feat-1", "head": "sha1", "is_pr_draft": false, "pr_author": "author", "labels": []string{"bug"}}},
		{vcs.EventPRUpdated, map[string]any{"repo": "o/r", "pr_number": 1, "branch": "feat-1", "head": "sha1", "is_pr_draft": false, "pr_author": "author", "labels": []string{"bug"}}},
		{vcs.EventPRReviewed, map[string]any{"repo": "o/r", "pr_number": 1, "branch": "feat-1", "head": "sha1", "review_state": "approved", "reviewer": "alice", "pr_author": "author", "is_pr_draft": false}},
		{vcs.EventPRUpdated, map[string]any{"repo": "o/r", "pr_number": 2, "branch": "feat-2", "head": "sha2", "is_pr_draft": true, "pr_author": "author", "labels": []string{}}},
		{vcs.EventPRPush, map[string]any{"repo": "o/r", "pr_number": 2, "branch": "feat-2", "head": "sha2", "is_pr_draft": true, "pr_author": "author", "labels": []string{}}},
		{vcs.EventPRReviewed, map[string]any{"repo": "o/r", "pr_number": 2, "branch": "feat-2", "head": "sha2", "review_state": "changes_requested", "reviewer": "carol", "pr_author": "author", "is_pr_draft": true}},
		{vcs.EventPRMerged, map[string]any{"repo": "o/r", "pr_number": 3, "branch": "feat-3", "head": "sha3", "is_pr_draft": false, "pr_author": "author", "labels": []string{}}},
		{vcs.EventCIUpdated, map[string]any{"repo": "o/r", "conclusion": "failure", "workflow_name": "CI", "branch": "feat-2", "head": "sha2"}},
		{vcs.EventPRUpdated, map[string]any{"repo": "o/r", "conclusion": "success", "workflow_name": "CI", "branch": "feat-1", "head": "sha1"}},
	}
	if !reflect.DeepEqual(gotEvents, want) {
		t.Fatalf("events:\n got %+v\nwant %+v", gotEvents, want)
	}
	for _, c := range *calls {
		if strings.HasPrefix(c, "/repos/o/r/pulls/4/") || strings.HasPrefix(c, "/repos/o/r/pulls/3/") {
			t.Errorf("reviews read for a stale or closed PR: %s", c)
		}
	}
	if (*calls)[0] != "/repos/o/r/pulls?state=all&sort=updated&direction=desc&per_page=30" {
		t.Errorf("pulls query = %s", (*calls)[0])
	}
}

func TestEventSourcePollsGitHubEnvironments(t *testing.T) {
	t.Setenv("FACTORY_GITHUB_CACHE_DIR", t.TempDir())
	srv, _ := pollServer(t, time.Now().UTC().Add(time.Hour)) // every change lies after Run starts
	def := core.Definition{Factory: core.FactoryConfig{
		Config: map[string]any{"vcs": map[string]core.ProviderConfig{"gh": {Adapter: vcsAdapter, Config: map[string]any{"url": srv.URL}}, "git": {Adapter: "local-git"}}},
		Environments: map[string]core.EnvironmentSpec{
			"main":  {VCS: "gh", Repos: []core.RepoSpec{repoSpec}},
			"local": {VCS: "git", Repos: []core.RepoSpec{{Name: "app"}}},
		},
	}}
	src, err := NewEventSource(def, map[string]any{"poll_interval": "10ms"})
	if err != nil || src == nil || src.Name() != "github-vcs" {
		t.Fatalf("src = %v, %v", src, err)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var mu sync.Mutex
	var got []core.Event
	go func() {
		_ = src.Run(ctx, func(ev core.Event) error {
			mu.Lock()
			defer mu.Unlock()
			got = append(got, ev)
			if len(got) == 6 {
				cancel()
			}
			return nil
		})
	}()
	<-ctx.Done()
	mu.Lock()
	defer mu.Unlock()
	if len(got) < 6 {
		t.Fatalf("got %d events before timeout", len(got))
	}
	for _, ev := range got {
		if ev.Environment != "main" {
			t.Fatalf("event %s has environment %q", ev.Kind, ev.Environment)
		}
	}

	def.Factory.Environments = map[string]core.EnvironmentSpec{"local": def.Factory.Environments["local"]}
	if src, err := NewEventSource(def, nil); err != nil || src != nil {
		t.Fatalf("without a GitHub environment the source must be nil, got %v, %v", src, err)
	}
	if _, err := NewEventSource(def, map[string]any{"poll_interval": "soon"}); err == nil {
		t.Fatal("an invalid poll_interval must be rejected")
	}
}

func TestVCSKittest(t *testing.T) {
	kittest.Run(t, func(t *testing.T) kittest.Harness {
		f, v := newFakeVCS(t)
		seq := 0
		return kittest.Harness{
			VCS:  v,
			Repo: repoSpec,
			CommitOn: func(branch, _, _ string) string {
				f.mu.Lock()
				defer f.mu.Unlock()
				seq++
				sha := "sha-" + branch + "-" + string(rune('a'+seq))
				f.heads[branch] = sha
				return sha
			},
		}
	})
}

func TestEventSourceUsesDefaultVCSWhenEnvVCSIsEmpty(t *testing.T) {
	t.Setenv("FACTORY_GITHUB_CACHE_DIR", t.TempDir())
	srv, _ := pollServer(t, time.Now().UTC().Add(-time.Hour))
	def := core.Definition{Factory: core.FactoryConfig{
		Config: map[string]any{"vcs": map[string]core.ProviderConfig{"gh": {Adapter: vcsAdapter, Config: map[string]any{"url": srv.URL}}}},
		Environments: map[string]core.EnvironmentSpec{
			"main": {Repos: []core.RepoSpec{repoSpec}},
		},
	}}
	src, err := NewEventSource(def, map[string]any{"poll_interval": "10ms"})
	if err != nil || src == nil {
		t.Fatalf("src = %v, err = %v", src, err)
	}
	es, ok := src.(*EventSource)
	if !ok || len(es.targets) != 1 || es.targets[0].env != "main" {
		t.Fatalf("targets = %+v", es)
	}
}

func TestEventSourceKeepsPollWindowWhenEmitFails(t *testing.T) {
	t.Setenv("FACTORY_GITHUB_CACHE_DIR", t.TempDir())
	t0 := time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC)
	srv, _ := pollServer(t, t0)
	def := core.Definition{Factory: core.FactoryConfig{
		Config:       map[string]any{"vcs": map[string]core.ProviderConfig{"gh": {Adapter: vcsAdapter, Config: map[string]any{"url": srv.URL}}}},
		Environments: map[string]core.EnvironmentSpec{"main": {VCS: "gh", Repos: []core.RepoSpec{repoSpec}}},
	}}
	src, err := NewEventSource(def, map[string]any{"poll_interval": "10ms"})
	if err != nil || src == nil {
		t.Fatalf("src = %v, %v", src, err)
	}
	// The window starts before the fixture events and the first poll begins after them, so a window that
	// advances past a failed emit would never see those events again.
	var clockMu sync.Mutex
	clockCalls := 0
	es := src.(*EventSource)
	es.now = func() time.Time {
		clockMu.Lock()
		defer clockMu.Unlock()
		clockCalls++
		if clockCalls <= 1 {
			return t0.Add(-time.Hour)
		}
		return t0.Add(time.Hour)
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	var mu sync.Mutex
	attempts := map[string]int{}
	var first string
	go func() {
		_ = es.Run(ctx, func(ev core.Event) error {
			mu.Lock()
			defer mu.Unlock()
			if first == "" {
				first = ev.Key
			}
			attempts[ev.Key]++
			if ev.Key == first && attempts[ev.Key] == 2 {
				cancel()
			}
			return errors.New("journal busy")
		})
	}()
	<-ctx.Done()
	mu.Lock()
	defer mu.Unlock()
	if attempts[first] < 2 {
		t.Fatalf("event %s offered %d times, want it offered again after the failed emit", first, attempts[first])
	}
}

func TestBotHumanReviewsAndResolveThreads(t *testing.T) {
	t.Setenv("FACTORY_GITHUB_CACHE_DIR", t.TempDir())
	var gqlQueries []string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/pulls":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"number": 7, "state": "open", "html_url": "https://gh/o/r/pull/7", "head": map[string]any{"sha": "abc"}, "base": map[string]any{"ref": "main"}, "user": map[string]any{"login": "bot"}}})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/pulls/7":
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 7, "state": "open", "html_url": "https://gh/o/r/pull/7", "head": map[string]any{"sha": "abc"}, "base": map[string]any{"ref": "main"}, "user": map[string]any{"login": "bot"}})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/pulls/7/reviews":
			_ = json.NewEncoder(w).Encode([]map[string]any{
				{"id": 1, "state": "COMMENTED", "commit_id": "abc", "body": "bot checked", "user": map[string]any{"login": "coderabbitai[bot]", "type": "Bot"}},
				{"id": 2, "state": "APPROVED", "commit_id": "abc", "body": "lgtm", "user": map[string]any{"login": "alice", "type": "User"}, "author_association": "MEMBER"},
			})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/commits/abc/check-runs":
			_ = json.NewEncoder(w).Encode(map[string]any{"check_runs": []map[string]any{{"status": "completed", "conclusion": "success"}}})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/commits/abc/status":
			_ = json.NewEncoder(w).Encode(map[string]any{"total_count": 0})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/pulls/7/files":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"filename": "main.go"}})
		case r.Method == http.MethodPost && r.URL.Path == "/graphql":
			var req struct {
				Query string `json:"query"`
			}
			_ = json.NewDecoder(r.Body).Decode(&req)
			gqlQueries = append(gqlQueries, req.Query)
			if strings.Contains(req.Query, "reviewThreads") {
				_ = json.NewEncoder(w).Encode(map[string]any{
					"data": map[string]any{
						"repository": map[string]any{
							"pullRequest": map[string]any{
								"reviewThreads": map[string]any{
									"nodes": []map[string]any{
										{"isResolved": false, "isOutdated": false},
										{"isResolved": true, "isOutdated": false},
										{"isResolved": false, "isOutdated": true},
									},
								},
							},
						},
					},
				})
				return
			}
			_ = json.NewEncoder(w).Encode(map[string]any{"data": map[string]any{}})
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	v, err := NewVCS("gh", vcs.Config{URL: srv.URL})
	if err != nil {
		t.Fatal(err)
	}
	// Single-segment repo name (matching workspacekit) must derive owner/name from URL.
	pr, err := v.ReadPR(context.Background(), core.RepoSpec{Name: "r", URL: "https://github.com/o/r.git"}, "feat")
	if err != nil {
		t.Fatalf("ReadPR: %v", err)
	}
	if pr.Repo != "o/r" || !pr.BotReviewedAtHead || !pr.HumanApprovedAtHead || pr.UnresolvedThreads != 1 {
		t.Fatalf("unexpected PRFacts: %+v", pr)
	}
	if strings.Join(pr.ReviewersAtHead, ",") != "alice,coderabbitai[bot]" || strings.Join(pr.ApproversAtHead, ",") != "alice" {
		t.Fatalf("unexpected reviewer lists: reviewers=%v approvers=%v", pr.ReviewersAtHead, pr.ApproversAtHead)
	}
	if err := v.Apply(context.Background(), core.Effect{
		Key:    "resolve-1",
		Kind:   vcs.EffectPRResolveThreads,
		Target: vcs.PRTarget("main", "o/r", "feat"),
		Args:   map[string]any{"replies": `[{"thread_id":"PRRT_1","body":"Fixed in abc"}]`},
	}); err != nil {
		t.Fatalf("pr.resolve_threads: %v", err)
	}
	joined := strings.Join(gqlQueries, "\n")
	if !strings.Contains(joined, "addPullRequestReviewThreadReply") || !strings.Contains(joined, "resolveReviewThread") {
		t.Fatalf("expected reply and resolve GraphQL mutations, got:\n%s", joined)
	}
}

func TestEventSourceSkipsReadOnlyContextRepos(t *testing.T) {
	t.Setenv("FACTORY_GITHUB_CACHE_DIR", t.TempDir())
	srv, _ := pollServer(t, time.Now().UTC().Add(-time.Hour))
	def := core.Definition{Factory: core.FactoryConfig{
		Config: map[string]any{"vcs": map[string]core.ProviderConfig{"gh": {Adapter: vcsAdapter, Config: map[string]any{"url": srv.URL}}}},
		Environments: map[string]core.EnvironmentSpec{
			"intake": {
				VCS: "gh",
				Repos: []core.RepoSpec{
					{Name: "app", URL: "https://github.com/o/app.git"},
					{Name: "docs", URL: "https://github.com/o/docs.git"},
				},
			},
			"app": {
				VCS: "gh",
				Repos: []core.RepoSpec{
					{Name: "app", URL: "https://github.com/o/app.git", Write: true},
					{Name: "docs", URL: "https://github.com/o/docs.git"},
				},
			},
		},
	}}
	src, err := NewEventSource(def, map[string]any{"poll_interval": "10ms"})
	if err != nil || src == nil {
		t.Fatalf("src=%v err=%v", src, err)
	}
	es := src.(*EventSource)
	if len(es.targets) != 1 || es.targets[0].env != "app" || es.targets[0].repo.Name != "app" {
		t.Fatalf("want only writable app target, got %+v", es.targets)
	}
}

func TestCIStateDegradesHTTP403ToPending(t *testing.T) {
	cases := []struct {
		name          string
		checkRunsCode int
		checkRunsBody string
		statusCode    int
		statusBody    string
		wantCI        string
	}{
		{"check-runs 403 empty status", 403, `{"message":"Resource not accessible by integration"}`, 200, `{"total_count":0,"state":"pending"}`, "pending"},
		{"check-runs 403 red status", 403, `{"message":"forbidden"}`, 200, `{"total_count":1,"state":"failure"}`, "red"},
		{"green check-runs status 403", 200, `{"check_runs":[{"status":"completed","conclusion":"success"}]}`, 403, `{"message":"forbidden"}`, "pending"},
		{"both 403", 403, `{"message":"forbidden"}`, 403, `{"message":"forbidden"}`, "pending"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("FACTORY_GITHUB_CACHE_DIR", t.TempDir())
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/check-runs"):
					w.WriteHeader(tc.checkRunsCode)
					_, _ = w.Write([]byte(tc.checkRunsBody))
				case strings.HasSuffix(r.URL.Path, "/actions/runs"):
					w.WriteHeader(http.StatusForbidden)
					_, _ = w.Write([]byte(`{"message":"Resource not accessible by integration"}`))
				case strings.HasSuffix(r.URL.Path, "/status"):
					w.WriteHeader(tc.statusCode)
					_, _ = w.Write([]byte(tc.statusBody))
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()
			v, err := NewVCS("gh", vcs.Config{URL: srv.URL, TokenEnv: "TEST_GH_TOKEN"})
			if err != nil {
				t.Fatal(err)
			}
			t.Setenv("TEST_GH_TOKEN", "tok")
			got, err := v.ciState(context.Background(), "o/r", "abc123")
			if err != nil {
				t.Fatalf("ciState returned error on 403: %v", err)
			}
			if got != tc.wantCI {
				t.Fatalf("ciState = %q, want %q", got, tc.wantCI)
			}
		})
	}
}

func TestCIStateUsesCITokenEnvWhenSet(t *testing.T) {
	t.Setenv("FACTORY_GITHUB_CACHE_DIR", t.TempDir())
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Authorization") != "Bearer ci-read-tok" {
			w.WriteHeader(http.StatusForbidden)
			_, _ = w.Write([]byte(`{"message":"Resource not accessible by integration"}`))
			return
		}
		switch {
		case strings.HasSuffix(r.URL.Path, "/check-runs"):
			_, _ = w.Write([]byte(`{"check_runs":[]}`))
		case strings.HasSuffix(r.URL.Path, "/status"):
			_, _ = w.Write([]byte(`{"total_count":1,"state":"success"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	t.Setenv("TEST_MAIN_GH_TOKEN", "app-tok")
	t.Setenv("TEST_GH_CI_TOKEN", "ci-read-tok")
	v, err := NewVCS("gh", vcs.Config{URL: srv.URL, TokenEnv: "TEST_MAIN_GH_TOKEN", Extra: map[string]any{"ci_token_env": "TEST_GH_CI_TOKEN"}})
	if err != nil {
		t.Fatal(err)
	}
	got, err := v.ciState(context.Background(), "o/r", "abc123")
	if err != nil || got != "green" {
		t.Fatalf("ciState with ci_token_env = %q, %v; want green", got, err)
	}

	// "unset" placeholder is ignored and falls back to main token (403 -> pending).
	t.Setenv("TEST_GH_CI_TOKEN", "unset")
	v2, err := NewVCS("gh", vcs.Config{URL: srv.URL, TokenEnv: "TEST_MAIN_GH_TOKEN", Extra: map[string]any{"ci_token_env": "TEST_GH_CI_TOKEN"}})
	if err != nil {
		t.Fatal(err)
	}
	got, err = v2.ciState(context.Background(), "o/r", "abc123")
	if err != nil || got != "pending" {
		t.Fatalf("ciState with unset ci_token_env = %q, %v; want pending", got, err)
	}

	// A misconfigured explicit ci_token_env surfaces its 403 instead of hiding it as "pending".
	t.Setenv("TEST_GH_CI_TOKEN", "bad-ci-tok")
	v3, err := NewVCS("gh", vcs.Config{URL: srv.URL, TokenEnv: "TEST_MAIN_GH_TOKEN", Extra: map[string]any{"ci_token_env": "TEST_GH_CI_TOKEN"}})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := v3.ciState(context.Background(), "o/r", "abc123"); err == nil {
		t.Fatal("ciState with forbidden explicit ci_token_env: want error, got nil")
	}
}

func TestCIStateFallsBackToActionsRunsForFineGrainedPAT(t *testing.T) {
	cases := []struct {
		name        string
		actionsCode int
		actionsBody string
		statusBody  string
		wantCI      string
		wantErr     bool
	}{
		{"green workflow and status", 200, `{"workflow_runs":[{"status":"completed","conclusion":"success"}]}`, `{"total_count":1,"state":"success"}`, "green", false},
		{"in_progress workflow", 200, `{"workflow_runs":[{"status":"in_progress","conclusion":""}]}`, `{"total_count":1,"state":"success"}`, "pending", false},
		{"failed workflow", 200, `{"workflow_runs":[{"status":"completed","conclusion":"failure"}]}`, `{"total_count":1,"state":"success"}`, "red", false},
		{"status only repo", 200, `{"workflow_runs":[]}`, `{"total_count":1,"state":"success"}`, "green", false},
		{"missing actions permission", 403, `{"message":"Resource not accessible by personal access token"}`, `{"total_count":1,"state":"success"}`, "", true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("FACTORY_GITHUB_CACHE_DIR", t.TempDir())
			srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
				switch {
				case strings.HasSuffix(r.URL.Path, "/check-runs"):
					w.WriteHeader(http.StatusForbidden)
					_, _ = w.Write([]byte(`{"message":"Resource not accessible by personal access token"}`))
				case strings.HasSuffix(r.URL.Path, "/actions/runs"):
					if r.URL.Query().Get("head_sha") != "abc123" {
						t.Errorf("actions/runs head_sha = %q, want abc123", r.URL.Query().Get("head_sha"))
					}
					w.WriteHeader(tc.actionsCode)
					_, _ = w.Write([]byte(tc.actionsBody))
				case strings.HasSuffix(r.URL.Path, "/status"):
					_, _ = w.Write([]byte(tc.statusBody))
				default:
					http.NotFound(w, r)
				}
			}))
			defer srv.Close()

			t.Setenv("TEST_MAIN_GH_TOKEN", "app-tok")
			t.Setenv("TEST_GH_CI_TOKEN", "github_pat_fake")
			v, err := NewVCS("gh", vcs.Config{URL: srv.URL, TokenEnv: "TEST_MAIN_GH_TOKEN", Extra: map[string]any{"ci_token_env": "TEST_GH_CI_TOKEN"}})
			if err != nil {
				t.Fatal(err)
			}
			got, err := v.ciState(context.Background(), "o/r", "abc123")
			if tc.wantErr {
				if err == nil {
					t.Fatal("want error, got nil")
				}
				return
			}
			if err != nil || got != tc.wantCI {
				t.Fatalf("ciState = %q, %v; want %q", got, err, tc.wantCI)
			}
		})
	}
}

func TestPRAssignAndAssigneesRead(t *testing.T) {
	t.Setenv("FACTORY_GITHUB_CACHE_DIR", t.TempDir())
	var assigned [][]string
	assignees := []map[string]string{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch {
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/pulls":
			_ = json.NewEncoder(w).Encode([]map[string]any{{"number": 7, "state": "open", "html_url": "https://gh/7", "user": map[string]string{"login": "bot"}, "head": map[string]string{"sha": "abc"}, "base": map[string]string{"ref": "main"}, "assignees": assignees}})
		case r.Method == http.MethodGet && r.URL.Path == "/repos/o/r/pulls/7":
			_ = json.NewEncoder(w).Encode(map[string]any{"number": 7, "state": "open", "html_url": "https://gh/7", "user": map[string]string{"login": "bot"}, "head": map[string]string{"sha": "abc"}, "base": map[string]string{"ref": "main"}, "assignees": assignees})
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/reviews"):
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/check-runs"):
			_, _ = w.Write([]byte(`{"check_runs":[]}`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/status"):
			_, _ = w.Write([]byte(`{"total_count":0,"state":"pending"}`))
		case r.Method == http.MethodGet && strings.HasSuffix(r.URL.Path, "/files"):
			_, _ = w.Write([]byte(`[]`))
		case r.Method == http.MethodPost && r.URL.Path == "/repos/o/r/issues/7/assignees":
			var body struct {
				Assignees []string `json:"assignees"`
			}
			_ = json.NewDecoder(r.Body).Decode(&body)
			assigned = append(assigned, body.Assignees)
			for _, a := range body.Assignees {
				assignees = append(assignees, map[string]string{"login": a})
			}
			w.WriteHeader(http.StatusCreated)
			_, _ = w.Write([]byte(`{}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()

	v, err := NewVCS("gh", vcs.Config{
		URL: srv.URL,
		Extra: map[string]any{
			"user_map": map[string]any{"evgenii.zakharchenko": "zaharchenko-evgeny"},
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	target := target("feat")
	if err := v.Apply(context.Background(), core.Effect{Kind: vcs.EffectPRAssign, Target: target, Args: map[string]any{"value": "evgenii.zakharchenko"}}); err != nil {
		t.Fatalf("pr.assign: %v", err)
	}
	if len(assigned) != 1 || len(assigned[0]) != 1 || assigned[0][0] != "zaharchenko-evgeny" {
		t.Fatalf("assigned = %v, want [[zaharchenko-evgeny]]", assigned)
	}
	facts, err := v.ReadPR(context.Background(), core.RepoSpec{Name: "o/r"}, "feat")
	if err != nil {
		t.Fatalf("ReadPR: %v", err)
	}
	if len(facts.Assignees) != 1 || facts.Assignees[0] != "zaharchenko-evgeny" {
		t.Fatalf("facts.Assignees = %v, want [zaharchenko-evgeny]", facts.Assignees)
	}
	// Idempotent: second assign for the same user skips the POST.
	if err := v.Apply(context.Background(), core.Effect{Kind: vcs.EffectPRAssign, Target: target, Args: map[string]any{"value": "evgenii.zakharchenko"}}); err != nil {
		t.Fatalf("pr.assign repeat: %v", err)
	}
	if len(assigned) != 1 {
		t.Fatalf("expected idempotent repeat to skip POST, got %v", assigned)
	}
}

func TestSummarizeReviewsPopulatesHumanReviewersAcrossCommits(t *testing.T) {
	f := &vcs.PRFacts{
		Head:   "new-head",
		Author: "jetbrains-air[bot]",
		Reviews: []vcs.Review{
			{Author: "jetbrains-air[bot]", IsBot: true, Head: "old-head", Verdict: "approve"},
			{Author: "rimash-jb", IsBot: false, Head: "old-head", Verdict: "request_changes"},
			{Author: "tgreenwood", IsBot: false, Head: "old-head", Verdict: "comment"},
			{Author: "jetbrains-air[bot]", IsBot: true, Head: "new-head", Verdict: "approve"},
		},
	}
	summarizeReviews(f)
	if strings.Join(f.HumanReviewers, ",") != "rimash-jb,tgreenwood" {
		t.Fatalf("HumanReviewers = %v, want [rimash-jb tgreenwood]", f.HumanReviewers)
	}
	if len(f.ReviewersAtHead) != 1 || f.ReviewersAtHead[0] != "jetbrains-air[bot]" {
		t.Fatalf("ReviewersAtHead = %v", f.ReviewersAtHead)
	}
}
