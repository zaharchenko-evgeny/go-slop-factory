package execplugin

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"slices"
	"sync"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	trackerkitkittest "github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit/kittest"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
	vcskittest "github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs/kittest"
)

func startPipeServer(t *testing.T, h ServerHandlers) *Client {
	t.Helper()
	ctx, cancel := context.WithCancel(context.Background())
	c2sR, c2sW := io.Pipe()
	s2cR, s2cW := io.Pipe()
	done := make(chan struct{})
	go func() {
		defer close(done)
		_ = Serve(ctx, c2sR, s2cW, h)
	}()
	c := newPipeClient(s2cR, c2sW)
	t.Cleanup(func() {
		cancel()
		_ = c2sW.Close()
		_ = c2sR.Close()
		_ = s2cW.Close()
		_ = s2cR.Close()
		<-done
	})
	return c
}

type memTaskStore struct {
	mu    sync.Mutex
	tasks map[string]*trackerkit.Task
}

func newMemTaskStore() *memTaskStore { return &memTaskStore{tasks: map[string]*trackerkit.Task{}} }

func cloneTask(src *trackerkit.Task) *trackerkit.Task {
	b, _ := json.Marshal(src)
	var dst trackerkit.Task
	_ = json.Unmarshal(b, &dst)
	return &dst
}

func (s *memTaskStore) Init(context.Context) error { return nil }

func (s *memTaskStore) Load(_ context.Context, id string) (*trackerkit.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	t, ok := s.tasks[id]
	if !ok {
		return nil, trackerkit.ErrNotFound
	}
	return cloneTask(t), nil
}

func (s *memTaskStore) Save(_ context.Context, t *trackerkit.Task) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.tasks[t.ID] = cloneTask(t)
	return nil
}

func (s *memTaskStore) All(context.Context) ([]*trackerkit.Task, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]*trackerkit.Task, 0, len(s.tasks))
	for _, t := range s.tasks {
		out = append(out, cloneTask(t))
	}
	return out, nil
}

func (s *memTaskStore) Lock(context.Context) (func(), error) { return func() {}, nil }

func (s *memTaskStore) URL(id string) string { return "mem://task/" + id }

func TestExecPluginTrackerKittest(t *testing.T) {
	trackerkitkittest.Run(t, func(t *testing.T) trackerkitkittest.Harness {
		store := newMemTaskStore()
		base := trackerkit.NewBase("t", trackerkitkittest.Config(), store)
		client := startPipeServer(t, ServerHandlers{Tracker: base})
		return trackerkitkittest.Harness{
			Tracker: &Tracker{name: "t", client: client},
			Put: func(tk *trackerkit.Task) {
				cp := cloneTask(tk)
				if cp.UpdatedAt.IsZero() {
					cp.UpdatedAt = time.Now().UTC()
				}
				_ = store.Save(context.Background(), cp)
			},
			Edit: func(id string, fn func(*trackerkit.Task)) {
				store.mu.Lock()
				defer store.mu.Unlock()
				tk := cloneTask(store.tasks[id])
				fn(tk)
				store.tasks[id] = tk
			},
		}
	})
}

type memVCSStore struct {
	mu      sync.Mutex
	heads   map[string]string
	prs     map[string]*vcs.PRFacts
	stages  map[string]string
	nextNum int
}

func newMemVCSStore() *memVCSStore {
	return &memVCSStore{heads: map[string]string{}, prs: map[string]*vcs.PRFacts{}, stages: map[string]string{}}
}

func (v *memVCSStore) Name() string { return "mem-vcs" }

func (v *memVCSStore) key(repo, branch string) string { return repo + "::" + branch }

func (v *memVCSStore) ReadPR(_ context.Context, repo core.RepoSpec, branch string) (*vcs.PRFacts, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	pr, ok := v.prs[v.key(repo.Name, branch)]
	if !ok {
		return nil, nil
	}
	cp := *pr
	cp.Reviews = slices.Clone(pr.Reviews)
	return &cp, nil
}

func (v *memVCSStore) PushBranch(_ context.Context, _, branch string) (string, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	return v.heads[branch], nil
}

func (v *memVCSStore) Apply(_ context.Context, eff core.Effect) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	repo := vcs.TargetRepo(eff)
	branch := vcs.TargetBranch(eff)
	k := v.key(repo, branch)
	pr := v.prs[k]
	if eff.Kind != vcs.EffectPROpen {
		if pr == nil {
			return fmt.Errorf("no pull request for %s %s", repo, branch)
		}
		if pr.Merged && eff.Kind != vcs.EffectPRMirrorStage {
			return fmt.Errorf("pull request #%d is already merged", pr.Number)
		}
		if want, ok := eff.Expect["head"]; ok && fmt.Sprint(want) != pr.Head {
			return &core.PreconditionError{EffectKey: eff.Key, Field: "head", Want: want, Got: pr.Head}
		}
	}
	switch eff.Kind {
	case vcs.EffectPROpen:
		if pr != nil && !pr.Merged {
			return nil
		}
		v.nextNum++
		v.prs[k] = &vcs.PRFacts{
			Number: v.nextNum,
			Repo:   repo,
			Branch: branch,
			Base:   "main",
			Head:   v.heads[branch],
			Author: "factory",
			CI:     "none",
		}
		return nil
	case vcs.EffectReviewPut:
		verdict := fmt.Sprint(eff.Args["verdict"])
		focus := fmt.Sprint(eff.Args["focus"])
		pr.Reviews = append(pr.Reviews, vcs.Review{
			ID:        fmt.Sprintf("r%d", len(pr.Reviews)+1),
			Author:    "factory",
			IsBot:     true,
			Verdict:   verdict,
			Focus:     focus,
			Head:      pr.Head,
			Body:      fmt.Sprint(eff.Args["body"]),
			CreatedAt: time.Now().UTC(),
		})
		if verdict == "approve" {
			pr.ApprovedAtHead = true
		} else if verdict == "request_changes" {
			pr.ChangesRequestedAtHead = true
		}
		return nil
	case vcs.EffectPRRequestReviewers:
		return nil
	case vcs.EffectPRMirrorStage:
		v.stages[k] = fmt.Sprint(eff.Args["value"])
		return nil
	case vcs.EffectBranchUpdate:
		return nil
	case vcs.EffectMerge:
		pr.Merged = true
		return nil
	default:
		return fmt.Errorf("unsupported effect %q", eff.Kind)
	}
}

func TestExecPluginVCSKittestAndPreconditionError(t *testing.T) {
	vcskittest.Run(t, func(t *testing.T) vcskittest.Harness {
		store := newMemVCSStore()
		client := startPipeServer(t, ServerHandlers{VCS: store})
		seq := 0
		return vcskittest.Harness{
			VCS:  &VCS{name: "exec-vcs", client: client},
			Repo: core.RepoSpec{Name: "app", Branch: "main"},
			CommitOn: func(branch, _, _ string) string {
				store.mu.Lock()
				defer store.mu.Unlock()
				seq++
				sha := fmt.Sprintf("sha-%s-%d", branch, seq)
				store.heads[branch] = sha
				if pr := store.prs[store.key("app", branch)]; pr != nil {
					pr.Head = sha
				}
				return sha
			},
		}
	})
}

func TestExecPluginServeEventSourceAndVCSRawFallback(t *testing.T) {
	client := startPipeServer(t, ServerHandlers{
		EventSource: func(_ context.Context, since time.Time) ([]core.Event, error) {
			return []core.Event{{Key: "es-1", Kind: "custom.tick", At: since}}, nil
		},
	})
	var evs []core.Event
	if err := client.Call(context.Background(), "event_source.poll", map[string]any{"since": time.Now().UTC()}, &evs); err != nil {
		t.Fatal(err)
	}
	if len(evs) != 1 || evs[0].Key != "es-1" {
		t.Fatalf("events = %+v", evs)
	}

	// Register VCS adapter using Raw fallback (command at top level instead of extra).
	reg := core.NewRegistry()
	if err := reg.Register(Plugin()); err != nil {
		t.Fatal(err)
	}
	cfg, err := vcs.ParseConfig(core.ProviderConfig{
		Adapter: adapterName,
		Config:  maps.Clone(map[string]any{"command": "true"}),
	})
	if err != nil {
		t.Fatal(err)
	}
	v, err := vcs.NewAdapter(reg, "ex", core.ProviderConfig{Adapter: adapterName, Config: cfg.Raw})
	if err != nil {
		t.Fatalf("NewAdapter with Raw fallback: %v", err)
	}
	_ = v.(interface{ Close() error }).Close()

	// PreconditionError from trackerkit/vcs survives JSON-RPC boundary.
	client2 := startPipeServer(t, ServerHandlers{Tracker: &precondTracker{}})
	tr := &Tracker{name: "p", client: client2}
	err = tr.Apply(context.Background(), core.Effect{Kind: core.EffectStageSet, Target: core.Ref{Kind: "task", Tracker: "p", ID: "1"}})
	var pe *core.PreconditionError
	if !errors.As(err, &pe) || pe.Field != "head" || pe.Want != "old-sha" || pe.Got != "new-sha" {
		t.Fatalf("expected PreconditionError with fields, got %v (%+v)", err, pe)
	}
}

type precondTracker struct{}

func (p *precondTracker) Name() string { return "p" }
func (p *precondTracker) ReadTask(context.Context, core.TaskRef) (core.TaskFacts, error) {
	return core.TaskFacts{}, nil
}
func (p *precondTracker) ListActive(context.Context, map[string]string) ([]core.TaskRef, error) {
	return nil, nil
}
func (p *precondTracker) EnsureStages(context.Context, []string) error { return nil }
func (p *precondTracker) Apply(_ context.Context, eff core.Effect) error {
	return &core.PreconditionError{EffectKey: eff.Key, Field: "head", Want: "old-sha", Got: "new-sha"}
}
func (p *precondTracker) Poll(context.Context, map[string]string, time.Time) ([]core.Event, error) {
	return nil, nil
}
