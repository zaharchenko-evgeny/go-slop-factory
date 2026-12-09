// Package localgit is an offline VCS/PR adapter for deterministic end-to-end
// tests. Repositories are bare git repos at <base_dir>/<repo>.git (or the
// RepoSpec.URL directory when that is the only one that exists); pull requests
// are JSON records in <base_dir>/<repo>.prs.json. Git facts (head, behind,
// conflicts, changed files) and merges use real git.
package localgit

import (
	"bytes"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

const adapter = "local-git"

type plugin struct{}

// Plugin registers the "local-git" VCS adapter.
func Plugin() core.Plugin { return plugin{} }

func (plugin) Name() string { return "vcs-local-git" }

func (plugin) Register(r *core.Registry) error {
	vcs.RegisterAdapter(r, adapter, func(name string, cfg vcs.Config) (vcs.VCS, error) {
		return New(name, cfg)
	})
	core.RegisterProviderDoc(r, core.ProviderDoc{Kind: core.DocKindVCS, Name: adapter,
		Summary: "Offline VCS over local bare repos for tests", ConfigPath: "factory.yaml: vcs.<name>", Doc: doc})
	return nil
}

//go:embed doc.md
var doc string

type reviewRec struct {
	ID        string    `json:"id"`
	Author    string    `json:"author"`
	IsBot     bool      `json:"is_bot"`
	Verdict   string    `json:"verdict"`
	Focus     string    `json:"focus,omitempty"`
	Head      string    `json:"head"`
	Body      string    `json:"body,omitempty"`
	CreatedAt time.Time `json:"created_at"`
}

type prRecord struct {
	Number     int         `json:"number"`
	Branch     string      `json:"branch"`
	Base       string      `json:"base"`
	Title      string      `json:"title,omitempty"`
	Body       string      `json:"body,omitempty"`
	Author     string      `json:"author,omitempty"`
	State      string      `json:"state"` // "open" | "merged"
	Reviewers  []string    `json:"reviewers,omitempty"`
	Stage      string      `json:"stage,omitempty"`
	Reviews    []reviewRec `json:"reviews,omitempty"`
	MergedHead string      `json:"merged_head,omitempty"`
	CreatedAt  time.Time   `json:"created_at"`
}

type prFile struct {
	Next int         `json:"next"`
	PRs  []*prRecord `json:"prs"`
}

// VCS implements vcs.VCS over local bare repositories.
type VCS struct {
	name    string
	baseDir string
	mu      sync.Mutex
	urls    map[string]string // repo name -> RepoSpec.URL seen by ReadPR
	// Now is the clock; tests may replace it.
	Now func() time.Time
}

// New builds the adapter; cfg.BaseDir is required.
func New(name string, cfg vcs.Config) (*VCS, error) {
	if cfg.BaseDir == "" {
		return nil, fmt.Errorf("vcs %q: local-git requires base_dir", name)
	}
	return &VCS{name: name, baseDir: cfg.BaseDir, urls: map[string]string{}, Now: func() time.Time { return time.Now().UTC() }}, nil
}

func (v *VCS) Name() string { return v.name }

func validateRepoName(repo string) error {
	if repo == "" {
		return errors.New("empty repo name")
	}
	if repo == "." || repo == ".." || strings.ContainsAny(repo, `/\`) {
		return fmt.Errorf("invalid repo name %q", repo)
	}
	return nil
}

// gitDir resolves the bare repository for a repo name.
func (v *VCS) gitDir(repo string) (string, error) {
	if err := validateRepoName(repo); err != nil {
		return "", err
	}
	p := filepath.Join(v.baseDir, repo+".git")
	if st, err := os.Stat(p); err == nil && st.IsDir() {
		return p, nil
	}
	if u := v.urls[repo]; u != "" {
		if st, err := os.Stat(u); err == nil && st.IsDir() {
			return u, nil
		}
	}
	return "", fmt.Errorf("vcs %s: no bare repo for %q at %s", v.name, repo, p)
}

func (v *VCS) prPath(repo string) string { return filepath.Join(v.baseDir, repo+".prs.json") }

func (v *VCS) load(repo string) (*prFile, error) {
	if err := validateRepoName(repo); err != nil {
		return nil, err
	}
	data, err := os.ReadFile(v.prPath(repo))
	if errors.Is(err, os.ErrNotExist) {
		return &prFile{Next: 1}, nil
	}
	if err != nil {
		return nil, err
	}
	var f prFile
	if err := json.Unmarshal(data, &f); err != nil {
		return nil, fmt.Errorf("%s: %w", v.prPath(repo), err)
	}
	if f.Next < 1 {
		f.Next = len(f.PRs) + 1
	}
	return &f, nil
}

func (v *VCS) save(repo string, f *prFile) error {
	p := v.prPath(repo)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return err
	}
	data, err := json.MarshalIndent(f, "", "  ")
	if err != nil {
		return err
	}
	tmp, err := os.CreateTemp(filepath.Dir(p), ".prs-*.tmp")
	if err != nil {
		return err
	}
	_, werr := tmp.Write(append(data, '\n'))
	cerr := tmp.Close()
	if err := errors.Join(werr, cerr); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	if err := os.Rename(tmp.Name(), p); err != nil {
		os.Remove(tmp.Name())
		return err
	}
	return nil
}

// find returns the PR for branch: the open one, else the most recent.
func (f *prFile) find(branch string) *prRecord {
	var last *prRecord
	for _, p := range f.PRs {
		if p.Branch != branch {
			continue
		}
		if p.State == "open" {
			return p
		}
		last = p
	}
	return last
}

func git(ctx context.Context, dir string, args ...string) (string, error) {
	_, out, err := gitCode(ctx, dir, args...)
	return out, err
}

// gitCode runs git and returns the exit code (-1 if it did not run) and stdout.
func gitCode(ctx context.Context, dir string, args ...string) (int, string, error) {
	cmd := exec.CommandContext(ctx, "git", args...)
	cmd.Dir = dir
	cmd.Env = append(os.Environ(),
		"GIT_TERMINAL_PROMPT=0",
		"GIT_AUTHOR_NAME=factory", "GIT_AUTHOR_EMAIL=factory@localhost",
		"GIT_COMMITTER_NAME=factory", "GIT_COMMITTER_EMAIL=factory@localhost")
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	err := cmd.Run()
	out := strings.TrimSpace(stdout.String())
	if err != nil {
		code := -1
		var ee *exec.ExitError
		if errors.As(err, &ee) {
			code = ee.ExitCode()
		}
		return code, out, fmt.Errorf("git %s: %w: %s", strings.Join(args, " "), err, strings.TrimSpace(stderr.String()))
	}
	return 0, out, nil
}

func revParse(ctx context.Context, gitDir, branch string) (string, error) {
	return git(ctx, gitDir, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch+"^{commit}")
}

func isAncestor(ctx context.Context, gitDir, anc, desc string) (bool, error) {
	code, _, err := gitCode(ctx, gitDir, "merge-base", "--is-ancestor", anc, desc)
	if code == 0 {
		return true, nil
	}
	if code == 1 {
		return false, nil
	}
	return false, err
}

// mergeTree returns the tree of merging b into a, or conflict=true.
func mergeTree(ctx context.Context, gitDir, a, b string) (tree string, conflict bool, err error) {
	code, out, err := gitCode(ctx, gitDir, "merge-tree", "--write-tree", "--no-messages", a, b)
	switch code {
	case 0:
		return strings.SplitN(out, "\n", 2)[0], false, nil
	case 1:
		return "", true, nil
	}
	return "", false, err
}

func (v *VCS) PushBranch(ctx context.Context, worktree, branch string) (string, error) {
	if _, err := git(ctx, worktree, "push", "origin", branch); err != nil {
		return "", err
	}
	sha, err := git(ctx, worktree, "rev-parse", "--verify", "--quiet", "refs/heads/"+branch)
	if err != nil {
		sha, err = git(ctx, worktree, "rev-parse", "HEAD")
	}
	return sha, err
}

func (v *VCS) ReadPR(ctx context.Context, repo core.RepoSpec, branch string) (*vcs.PRFacts, error) {
	pr, dir, err := v.lookup(repo, branch)
	if pr == nil || err != nil {
		return nil, err
	}
	facts := &vcs.PRFacts{
		Number: pr.Number, Repo: repo.Name, Branch: pr.Branch, Base: pr.Base, Author: pr.Author, CI: "none",
		Merged: pr.State == "merged", URL: "file://" + v.prPath(repo.Name) + "#" + strconv.Itoa(pr.Number),
	}
	for _, r := range pr.Reviews {
		facts.Reviews = append(facts.Reviews, vcs.Review{ID: r.ID, Author: r.Author, IsBot: r.IsBot, Verdict: r.Verdict, Focus: r.Focus, Head: r.Head, Body: r.Body, CreatedAt: r.CreatedAt})
	}
	if facts.Merged {
		facts.Head = pr.MergedHead
		return facts, nil
	}
	head, err := revParse(ctx, dir, pr.Branch)
	if err != nil {
		return nil, fmt.Errorf("branch %q of %s: %w", pr.Branch, repo.Name, err)
	}
	facts.Head = head
	for _, r := range pr.Reviews {
		if r.Head != head {
			continue
		}
		switch r.Verdict {
		case "approve":
			facts.ApprovedAtHead = true
		case "request_changes":
			facts.ChangesRequestedAtHead = true
		}
	}
	facts.ApprovedAtHead = facts.ApprovedAtHead && !facts.ChangesRequestedAtHead
	baseTip, err := revParse(ctx, dir, pr.Base)
	if err != nil {
		return nil, fmt.Errorf("base %q of %s: %w", pr.Base, repo.Name, err)
	}
	if facts.Behind, err = isBehind(ctx, dir, head, baseTip); err != nil {
		return nil, err
	}
	if _, conflict, err := mergeTree(ctx, dir, baseTip, head); err != nil {
		return nil, err
	} else {
		facts.Conflicting = conflict
	}
	names, err := git(ctx, dir, "diff", "--name-only", baseTip+"..."+head)
	if err != nil {
		return nil, err
	}
	for _, n := range strings.Split(names, "\n") {
		n = strings.TrimSpace(n)
		if n != "" && !strings.HasPrefix(n, ".factory/") {
			facts.ProductChanged = true
			break
		}
	}
	return facts, nil
}

// lookup reads the PR record of branch under mu. The git reads that follow need no lock: Apply
// replaces the PR file atomically and git serializes ref updates itself.
func (v *VCS) lookup(repo core.RepoSpec, branch string) (*prRecord, string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if repo.URL != "" {
		v.urls[repo.Name] = repo.URL
	}
	f, err := v.load(repo.Name)
	if err != nil {
		return nil, "", err
	}
	pr := f.find(branch)
	if pr == nil {
		return nil, "", nil
	}
	dir, err := v.gitDir(repo.Name)
	if err != nil {
		return nil, "", err
	}
	return pr, dir, nil
}

func isBehind(ctx context.Context, dir, head, baseTip string) (bool, error) {
	n, err := git(ctx, dir, "rev-list", "--count", head+".."+baseTip)
	if err != nil {
		return false, err
	}
	return n != "0", nil
}

func (v *VCS) Apply(ctx context.Context, eff core.Effect) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	repo := vcs.TargetRepo(eff)
	f, err := v.load(repo)
	if err != nil {
		return err
	}
	dir, err := v.gitDir(repo)
	if err != nil {
		return err
	}
	branch := vcs.TargetBranch(eff)
	if branch == "" {
		return fmt.Errorf("effect %s has no target branch", eff.Kind)
	}
	var pr *prRecord
	if eff.Kind != vcs.EffectPROpen {
		if pr = f.find(branch); pr == nil {
			return fmt.Errorf("no pull request for %s %s", repo, branch)
		}
		if pr.State != "open" && eff.Kind != vcs.EffectPRMirrorStage {
			return fmt.Errorf("pull request #%d of %s is %s", pr.Number, repo, pr.State)
		}
	}
	changed := true
	switch eff.Kind {
	case vcs.EffectPROpen:
		changed, err = v.open(ctx, f, dir, eff)
	case vcs.EffectReviewPut:
		changed, err = v.review(ctx, dir, pr, eff)
	case vcs.EffectPRRequestReviewers:
		changed = addReviewers(pr, eff)
	case vcs.EffectPRMirrorStage:
		pr.Stage = argStr(eff.Args["value"])
	case vcs.EffectBranchUpdate:
		changed, err = updateBranch(ctx, dir, pr, eff)
	case vcs.EffectMerge:
		err = merge(ctx, dir, pr, eff)
	default:
		return fmt.Errorf("vcs %s: unsupported effect %q", v.name, eff.Kind)
	}
	if err != nil || !changed {
		return err
	}
	return v.save(repo, f)
}

func argStr(x any) string {
	if x == nil {
		return ""
	}
	return strings.TrimSpace(fmt.Sprint(x))
}

func (v *VCS) open(ctx context.Context, f *prFile, dir string, eff core.Effect) (bool, error) {
	branch := vcs.TargetBranch(eff)
	if p := f.find(branch); p != nil && p.State == "open" {
		return false, nil
	}
	if _, err := revParse(ctx, dir, branch); err != nil {
		return false, fmt.Errorf("cannot open PR: branch %q not found in %s", branch, dir)
	}
	base := argStr(eff.Args["base"])
	if base == "" {
		base, _ = git(ctx, dir, "symbolic-ref", "--short", "HEAD")
	}
	if base == "" {
		base = "main"
	}
	if _, err := revParse(ctx, dir, base); err != nil {
		return false, fmt.Errorf("cannot open PR: base branch %q not found in %s", base, dir)
	}
	author := argStr(eff.Args["author"])
	if author == "" {
		author = "factory"
	}
	f.PRs = append(f.PRs, &prRecord{
		Number: f.Next, Branch: branch, Base: base, Title: argStr(eff.Args["title"]), Body: argStr(eff.Args["body"]),
		Author: author, State: "open", CreatedAt: v.Now(),
	})
	f.Next++
	return true, nil
}

func checkHead(eff core.Effect, actual string) error {
	want, ok := eff.Expect["head"]
	if !ok {
		return nil
	}
	if argStr(want) != actual {
		return &core.PreconditionError{EffectKey: eff.Key, Field: "head", Want: want, Got: actual}
	}
	return nil
}

func (v *VCS) review(ctx context.Context, dir string, pr *prRecord, eff core.Effect) (bool, error) {
	head, err := revParse(ctx, dir, pr.Branch)
	if err != nil {
		return false, err
	}
	if err := checkHead(eff, head); err != nil {
		return false, err
	}
	focus := argStr(eff.Args["focus"])
	for _, r := range pr.Reviews {
		if r.Head == head && r.Focus == focus {
			return false, nil
		}
	}
	verdict := strings.ReplaceAll(strings.ToLower(argStr(eff.Args["verdict"])), "-", "_")
	switch verdict {
	case "approve", "request_changes", "comment":
	case "":
		verdict = "comment"
	default:
		return false, fmt.Errorf("review.put: unknown verdict %q", verdict)
	}
	author := argStr(eff.Args["author"])
	if author == "" {
		author = "factory"
	}
	pr.Reviews = append(pr.Reviews, reviewRec{
		ID: "r" + strconv.Itoa(len(pr.Reviews)+1), Author: author, IsBot: true, Verdict: verdict, Focus: focus,
		Head: head, Body: argStr(eff.Args["body"]), CreatedAt: v.Now(),
	})
	return true, nil
}

func addReviewers(pr *prRecord, eff core.Effect) bool {
	var names []string
	switch t := eff.Args["reviewers"].(type) {
	case []string:
		names = t
	case []any:
		for _, x := range t {
			names = append(names, argStr(x))
		}
	}
	if len(names) == 0 {
		if s := argStr(eff.Args["value"]); s != "" {
			names = []string{s}
		}
	}
	changed := false
	for _, n := range names {
		dup := false
		for _, e := range pr.Reviewers {
			dup = dup || e == n
		}
		if n != "" && !dup {
			pr.Reviewers = append(pr.Reviewers, n)
			changed = true
		}
	}
	return changed
}

func commit(ctx context.Context, dir, tree, msg string, parents ...string) (string, error) {
	args := []string{"commit-tree", tree, "-m", msg}
	for _, p := range parents {
		args = append(args, "-p", p)
	}
	return git(ctx, dir, args...)
}

func updateBranch(ctx context.Context, dir string, pr *prRecord, eff core.Effect) (bool, error) {
	head, err := revParse(ctx, dir, pr.Branch)
	if err != nil {
		return false, err
	}
	if err := checkHead(eff, head); err != nil {
		return false, err
	}
	baseTip, err := revParse(ctx, dir, pr.Base)
	if err != nil {
		return false, err
	}
	if ok, err := isAncestor(ctx, dir, baseTip, head); err != nil || ok {
		return false, err
	}
	tree, conflict, err := mergeTree(ctx, dir, head, baseTip)
	if err != nil {
		return false, err
	}
	if conflict {
		return false, fmt.Errorf("branch.update: %s conflicts with %s", pr.Branch, pr.Base)
	}
	c, err := commit(ctx, dir, tree, fmt.Sprintf("Merge %s into %s", pr.Base, pr.Branch), head, baseTip)
	if err != nil {
		return false, err
	}
	_, err = git(ctx, dir, "update-ref", "refs/heads/"+pr.Branch, c, head)
	return false, err
}

func merge(ctx context.Context, dir string, pr *prRecord, eff core.Effect) error {
	head, err := revParse(ctx, dir, pr.Branch)
	if err != nil {
		return err
	}
	if _, ok := eff.Expect["head"]; !ok {
		return errors.New("merge requires expect.head")
	}
	if err := checkHead(eff, head); err != nil {
		return err
	}
	baseTip, err := revParse(ctx, dir, pr.Base)
	if err != nil {
		return err
	}
	merged, err := isAncestor(ctx, dir, head, baseTip)
	if err != nil {
		return err
	}
	if !merged {
		tree, conflict, err := mergeTree(ctx, dir, baseTip, head)
		if err != nil {
			return err
		}
		if conflict {
			return fmt.Errorf("merge: %s conflicts with %s", pr.Branch, pr.Base)
		}
		msg := fmt.Sprintf("Merge pull request #%d from %s", pr.Number, pr.Branch)
		if pr.Title != "" {
			msg += "\n\n" + pr.Title
		}
		c, err := commit(ctx, dir, tree, msg, baseTip, head)
		if err != nil {
			return err
		}
		if _, err := git(ctx, dir, "update-ref", "refs/heads/"+pr.Base, c, baseTip); err != nil {
			return err
		}
	}
	pr.State, pr.MergedHead = "merged", head
	return nil
}
