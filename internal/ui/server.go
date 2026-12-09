// Package ui serves the read-only progress UI of one factory: an embedded
// HTML page, a JSON API, a multi-factory overview and a static snapshot exporter.
package ui

import (
	"bytes"
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

//go:embed static/*
var staticFS embed.FS

// snapshotMarker in index.html is replaced by the inlined snapshot on export.
const snapshotMarker = "<!--SNAPSHOT-->"

// RunJournal is a journal the UI reads runs from and closes when it opened it.
type RunJournal interface {
	runtimekit.RunStore
	Close() error
}

// Options configures a Server.
type Options struct {
	Engine           *core.Engine
	Journal          runtimekit.RunStore                          // optional: nil in read-only tracker mode
	StateDir         *statekit.StateDir                           // optional: enables run logs and the "current" factory marker
	FactoriesBaseDir string                                       // optional: enables the --all overview
	JournalOpener    func(factoryName string) (RunJournal, error) // opens a factory's journal for --all; nil hides run counts
	Now              func() time.Time
}

// Server is the read-only UI. It never mutates trackers, VCS hosts or the journal.
type Server struct {
	opts Options
	now  func() time.Time
}

// NewServer builds a Server from opts.
func NewServer(opts Options) *Server {
	now := opts.Now
	if now == nil && opts.Engine != nil {
		now = opts.Engine.Now
	}
	if now == nil {
		now = time.Now
	}
	return &Server{opts: opts, now: now}
}

// ---- view types ----

type EnvInfo struct {
	Name    string   `json:"name"`
	Tracker string   `json:"tracker"`
	VCS     string   `json:"vcs,omitempty"`
	Repos   []string `json:"repos"`
}

type StageInfo struct {
	Name           string  `json:"name"`
	Kind           string  `json:"kind"`
	Owner          string  `json:"owner,omitempty"`
	TimeoutMinutes float64 `json:"timeout_minutes,omitempty"`
	Wait           string  `json:"wait,omitempty"`
}

type NodeInfo struct {
	Name         string   `json:"name"`
	Agent        string   `json:"agent"`
	Environments []string `json:"environments"`
	On           []string `json:"on"`
	Output       string   `json:"output,omitempty"`
	Outcomes     []string `json:"outcomes"`
}

type RuleInfo struct {
	ID           string   `json:"id"`
	On           []string `json:"on"`
	When         string   `json:"when,omitempty"`
	Environments []string `json:"environments,omitempty"`
}

// Edge connects stages, nodes and rules: "owns" (stage -> node), "sets" (node/rule -> stage).
type Edge struct {
	From  string `json:"from"`
	To    string `json:"to"`
	Kind  string `json:"kind"`
	Label string `json:"label,omitempty"`
}

type WorkflowInfo struct {
	Nodes []NodeInfo `json:"nodes"`
	Rules []RuleInfo `json:"rules"`
	Edges []Edge     `json:"edges"`
}

// FactoryInfo is the /api/factory payload.
type FactoryInfo struct {
	Name         string       `json:"name"`
	Surface      string       `json:"surface"`
	Owner        string       `json:"owner,omitempty"`
	Environments []EnvInfo    `json:"environments"`
	Stages       []StageInfo  `json:"stages"`
	Workflow     WorkflowInfo `json:"workflow"`
	ActiveRuns   int          `json:"active_runs"`
}

type PRSummary struct {
	Number int    `json:"number"`
	CI     string `json:"ci"`
	Head   string `json:"head"`
	URL    string `json:"url"`
}

type TaskCard struct {
	Tracker         string     `json:"tracker"`
	ID              string     `json:"id"`
	Environment     string     `json:"environment"`
	Title           string     `json:"title"`
	Stage           string     `json:"stage"`
	Labels          []string   `json:"labels"`
	Assignee        string     `json:"assignee,omitempty"`
	URL             string     `json:"url,omitempty"`
	StageSince      *time.Time `json:"stage_since,omitempty"`
	StageAgeMinutes float64    `json:"stage_age_minutes"`
	TimeoutMinutes  float64    `json:"timeout_minutes,omitempty"`
	Overdue         bool       `json:"overdue"`
	PR              *PRSummary `json:"pr,omitempty"`
}

type StageGroup struct {
	Stage string     `json:"stage"`
	Kind  string     `json:"kind"`
	Tasks []TaskCard `json:"tasks"`
}

// TasksInfo is the /api/tasks payload.
type TasksInfo struct {
	Stages  []StageGroup `json:"stages"`
	Total   int          `json:"total"`
	Overdue int          `json:"overdue"`
	Errors  []string     `json:"errors"`
}

type RunView struct {
	RunID       string     `json:"run_id"`
	Environment string     `json:"environment"`
	Tracker     string     `json:"tracker"`
	TaskID      string     `json:"task_id"`
	Node        string     `json:"node"`
	Executor    string     `json:"executor"`
	State       string     `json:"state"`
	StartedAt   time.Time  `json:"started_at"`
	FinishedAt  *time.Time `json:"finished_at,omitempty"`
	Outcome     string     `json:"outcome"`
	Note        string     `json:"note"`
}

// TaskDetail is the /api/tasks/{tracker}/{id} payload.
type TaskDetail struct {
	Task     core.TaskFacts               `json:"task"`
	Labels   []string                     `json:"labels"`
	Body     string                       `json:"body,omitempty"`
	PR       *vcs.PRFacts                 `json:"pr,omitempty"`
	History  []trackerkit.StageTransition `json:"history"`
	Comments []trackerkit.Comment         `json:"comments"`
	Runs     []RunView                    `json:"runs"`
}

// FactoryEntry is one row of /api/factories.
type FactoryEntry struct {
	Name       string     `json:"name"`
	Owner      string     `json:"owner"`
	Current    bool       `json:"current"`
	Runs       int        `json:"runs"`
	ActiveRuns int        `json:"active_runs"`
	LastRunAt  *time.Time `json:"last_run_at,omitempty"`
}

// SnapshotData is everything the static UI needs, collected at one moment.
type SnapshotData struct {
	GeneratedAt time.Time             `json:"generated_at"`
	Factory     FactoryInfo           `json:"factory"`
	Tasks       TasksInfo             `json:"tasks"`
	Details     map[string]TaskDetail `json:"details"` // key "tracker/id"
	Runs        []RunView             `json:"runs"`
	Factories   []FactoryEntry        `json:"factories"`
}

// ---- HTTP ----

// Handler returns the read-only HTTP handler.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{$}", func(w http.ResponseWriter, r *http.Request) {
		page, err := indexHTML()
		if err != nil {
			fail(w, http.StatusInternalServerError, err)
			return
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.Write(bytes.Replace(page, []byte(snapshotMarker), nil, 1))
	})
	mux.HandleFunc("GET /api/factory", func(w http.ResponseWriter, r *http.Request) {
		info, err := s.factoryInfo(r.Context())
		reply(w, info, err)
	})
	mux.HandleFunc("GET /api/tasks", func(w http.ResponseWriter, r *http.Request) {
		info, err := s.tasks(r.Context())
		reply(w, info, err)
	})
	mux.HandleFunc("GET /api/tasks/{tracker}/{id}", func(w http.ResponseWriter, r *http.Request) {
		d, err := s.taskDetail(r.Context(), r.PathValue("tracker"), r.PathValue("id"))
		if err != nil {
			fail(w, http.StatusNotFound, err)
			return
		}
		reply(w, d, nil)
	})
	mux.HandleFunc("GET /api/runs/{runID}/logs", s.serveLogs)
	mux.HandleFunc("GET /api/factories", func(w http.ResponseWriter, r *http.Request) {
		list, err := s.factories(r.Context())
		reply(w, list, err)
	})
	return mux
}

func reply(w http.ResponseWriter, v any, err error) {
	if err != nil {
		fail(w, http.StatusInternalServerError, err)
		return
	}
	w.Header().Set("Content-Type", "application/json")
	json.NewEncoder(w).Encode(v)
}

func fail(w http.ResponseWriter, code int, err error) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(code)
	json.NewEncoder(w).Encode(map[string]string{"error": err.Error()})
}

func (s *Server) serveLogs(w http.ResponseWriter, r *http.Request) {
	id := r.PathValue("runID")
	if id == "" || id == "." || strings.Contains(id, "..") || strings.ContainsAny(id, `/\`) || strings.ContainsRune(id, 0) {
		fail(w, http.StatusBadRequest, errors.New("invalid run id"))
		return
	}
	if s.opts.StateDir == nil {
		fail(w, http.StatusNotFound, errors.New("no state directory configured"))
		return
	}
	data, err := os.ReadFile(filepath.Join(s.opts.StateDir.LogsDir(), id, "output.log"))
	if err != nil {
		fail(w, http.StatusNotFound, fmt.Errorf("no log for run %s", id))
		return
	}
	w.Header().Set("Content-Type", "text/plain; charset=utf-8")
	w.Write(data)
}

func indexHTML() ([]byte, error) { return staticFS.ReadFile("static/index.html") }

// ---- collectors ----

func (s *Server) def() core.Definition { return s.opts.Engine.Workflow().Definition }

func sortedKeys[V any](m map[string]V) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func nonNil[T any](s []T) []T {
	if s == nil {
		return []T{}
	}
	return s
}

func (s *Server) factoryInfo(ctx context.Context) (FactoryInfo, error) {
	if s.opts.Engine == nil {
		return FactoryInfo{}, errors.New("no engine configured")
	}
	def := s.def()
	cw := s.opts.Engine.Workflow()
	info := FactoryInfo{
		Name: def.Factory.Name, Surface: def.Factory.Surface, Owner: def.Factory.Owner,
		Environments: []EnvInfo{}, Stages: []StageInfo{},
	}
	for _, name := range sortedKeys(def.Factory.Environments) {
		e := def.Factory.Environments[name]
		env := EnvInfo{Name: name, Tracker: e.Tracker, VCS: e.VCS, Repos: []string{}}
		for _, r := range e.Repos {
			env.Repos = append(env.Repos, r.Name)
		}
		info.Environments = append(info.Environments, env)
	}
	for _, name := range sortedKeys(cw.Stages) {
		st := cw.Stages[name]
		info.Stages = append(info.Stages, StageInfo{
			Name: st.Name, Kind: string(st.Kind), Owner: st.OwnerNode,
			TimeoutMinutes: st.Timeout.Minutes(), Wait: st.WaitSource,
		})
	}
	info.Workflow = workflowInfo(def, cw)
	if s.opts.Journal != nil {
		active, err := s.opts.Journal.ListActiveRuns(ctx)
		if err != nil {
			return info, err
		}
		info.ActiveRuns = len(active)
	}
	return info, nil
}

func workflowInfo(def core.Definition, cw *core.CompiledWorkflow) WorkflowInfo {
	wf := WorkflowInfo{Nodes: []NodeInfo{}, Rules: []RuleInfo{}, Edges: []Edge{}}
	for _, name := range sortedKeys(def.Workflow.Nodes) {
		n := def.Workflow.Nodes[name]
		wf.Nodes = append(wf.Nodes, NodeInfo{
			Name: name, Agent: n.Agent, Environments: nonNil(def.Workflow.EffectiveEnvironments(n, def.Factory.Environments)),
			On: nonNil(n.On), Output: string(n.Output), Outcomes: nonNil(sortedKeys(n.Outcomes)),
		})
		for _, oc := range sortedKeys(n.Outcomes) {
			for _, to := range stageSets(n.Outcomes[oc].Do) {
				wf.Edges = append(wf.Edges, Edge{From: name, To: to, Kind: "sets", Label: oc})
			}
		}
	}
	for _, r := range def.Workflow.Rules {
		wf.Rules = append(wf.Rules, RuleInfo{ID: r.ID, On: nonNil(r.On), When: r.When, Environments: r.Environments})
		for _, to := range stageSets(r.Do) {
			wf.Edges = append(wf.Edges, Edge{From: r.ID, To: to, Kind: "sets", Label: "rule"})
		}
	}
	for _, name := range sortedKeys(cw.Stages) {
		st := cw.Stages[name]
		if st.Kind == core.StageWorking {
			wf.Edges = append(wf.Edges, Edge{From: name, To: st.OwnerNode, Kind: "owns"})
			if st.NextOnEvidence != "" {
				wf.Edges = append(wf.Edges, Edge{From: name, To: st.NextOnEvidence, Kind: "sets", Label: "evidence"})
			}
		}
	}
	return wf
}

// stageSets lists target stages of `stage.set` entries in an authored do-list.
func stageSets(do []map[string]any) []string {
	var out []string
	for _, item := range do {
		if v, ok := item[core.EffectStageSet].(string); ok {
			out = append(out, v)
		}
	}
	return out
}

func (s *Server) tasks(ctx context.Context) (TasksInfo, error) {
	if s.opts.Engine == nil {
		return TasksInfo{}, errors.New("no engine configured")
	}
	cw, def := s.opts.Engine.Workflow(), s.def()
	now := s.now()
	out := TasksInfo{Stages: []StageGroup{}, Errors: []string{}}
	groups := map[string]*StageGroup{}
	seen := map[string]bool{}
	for _, envName := range sortedKeys(def.Factory.Environments) {
		env := def.Factory.Environments[envName]
		tr, ok := s.opts.Engine.Tracker(env.Tracker)
		if !ok {
			continue
		}
		refs, err := tr.ListActive(ctx, env.Scope)
		if err != nil {
			out.Errors = append(out.Errors, fmt.Sprintf("env %s: %v", envName, err))
			continue
		}
		for _, ref := range refs {
			if ref.Tracker == "" {
				ref.Tracker = env.Tracker
			}
			key := ref.Tracker + "/" + ref.ID
			if seen[key] {
				continue
			}
			seen[key] = true
			facts, err := s.readFacts(ctx, envName, ref)
			if err != nil {
				out.Errors = append(out.Errors, fmt.Sprintf("%s: %v", key, err))
				continue
			}
			card := card(facts, envName, cw, now)
			g := groups[card.Stage]
			if g == nil {
				g = &StageGroup{Stage: card.Stage, Kind: string(cw.Stages[card.Stage].Kind), Tasks: []TaskCard{}}
				if g.Kind == "" {
					g.Kind = "unknown"
				}
				groups[card.Stage] = g
			}
			g.Tasks = append(g.Tasks, card)
			out.Total++
			if card.Overdue {
				out.Overdue++
			}
		}
	}
	// Every configured stage appears (kind order: waiting, working, final), then unknown stages.
	for _, kind := range []string{string(core.StageWaiting), string(core.StageWorking), string(core.StageFinal), "unknown"} {
		for _, name := range sortedKeys(groups) {
			if groups[name].Kind == kind {
				out.Stages = append(out.Stages, *groups[name])
			}
		}
	}
	return out, nil
}

// readFacts reads task + PR; if PR lookup fails the task is still returned.
func (s *Server) readFacts(ctx context.Context, env string, ref core.TaskRef) (core.Facts, error) {
	facts, err := s.opts.Engine.ReadFacts(ctx, env, ref, nil)
	if err == nil {
		return facts, nil
	}
	tr, ok := s.opts.Engine.Tracker(ref.Tracker)
	if !ok {
		return core.Facts{}, err
	}
	tf, terr := tr.ReadTask(ctx, ref)
	if terr != nil {
		return core.Facts{}, terr
	}
	return core.Facts{Task: tf}, nil
}

func card(f core.Facts, env string, cw *core.CompiledWorkflow, now time.Time) TaskCard {
	t := f.Task
	c := TaskCard{
		Tracker: t.Tracker, ID: t.ID, Environment: env, Title: t.Title, Stage: t.Stage,
		Labels: nonNil(trackerkit.Labels(t)), Assignee: trackerkit.Assignee(t), URL: t.URL,
	}
	if !t.StageSince.IsZero() {
		since := t.StageSince
		c.StageSince = &since
		c.StageAgeMinutes = now.Sub(since).Minutes()
	}
	if st, ok := cw.Stages[t.Stage]; ok && st.Kind == core.StageWorking {
		c.TimeoutMinutes = st.Timeout.Minutes()
		c.Overdue = c.StageSince != nil && now.Sub(*c.StageSince) > st.Timeout
	}
	if pr := vcs.PRFromFacts(f); pr != nil {
		c.PR = &PRSummary{Number: pr.Number, CI: pr.CI, Head: pr.Head, URL: pr.URL}
	}
	return c
}

func (s *Server) taskDetail(ctx context.Context, tracker, id string) (TaskDetail, error) {
	if s.opts.Engine == nil {
		return TaskDetail{}, errors.New("no engine configured")
	}
	if _, ok := s.opts.Engine.Tracker(tracker); !ok {
		return TaskDetail{}, fmt.Errorf("unknown tracker %q", tracker)
	}
	// No matching environment still shows the task; the facts just carry no environment.
	env, _, _, _ := s.opts.Engine.ResolveEnvironment(ctx, "", tracker, id)
	facts, err := s.readFacts(ctx, env, core.TaskRef{Tracker: tracker, ID: id})
	if err != nil {
		return TaskDetail{}, err
	}
	d := TaskDetail{
		Task:     facts.Task,
		Labels:   nonNil(trackerkit.Labels(facts.Task)),
		Body:     trackerkit.Body(facts.Task),
		PR:       vcs.PRFromFacts(facts),
		History:  nonNil(trackerkit.History(facts.Task)),
		Comments: nonNil(trackerkit.Comments(facts.Task)),
		Runs:     []RunView{},
	}
	runs, err := s.runs(ctx)
	if err != nil {
		return d, err
	}
	for _, r := range runs {
		if r.Tracker == tracker && r.TaskID == id {
			d.Runs = append(d.Runs, r)
		}
	}
	return d, nil
}

func (s *Server) runs(ctx context.Context) ([]RunView, error) {
	out := []RunView{}
	if s.opts.Journal == nil {
		return out, nil
	}
	recs, err := s.opts.Journal.ListRuns(ctx, 500)
	if err != nil {
		return out, err
	}
	for _, r := range recs {
		v := RunView{
			RunID: string(r.RunID), Environment: r.Environment, Tracker: r.Tracker, TaskID: r.TaskID,
			Node: r.Node, Executor: r.Executor, State: string(r.State), StartedAt: r.StartedAt,
			Outcome: r.Outcome, Note: r.Note,
		}
		if !r.FinishedAt.IsZero() {
			fin := r.FinishedAt
			v.FinishedAt = &fin
		}
		out = append(out, v)
	}
	return out, nil
}

func (s *Server) factories(ctx context.Context) ([]FactoryEntry, error) {
	out := []FactoryEntry{}
	if s.opts.FactoriesBaseDir == "" {
		return out, nil
	}
	names, err := statekit.ListFactories(s.opts.FactoriesBaseDir)
	if err != nil {
		return out, err
	}
	for _, name := range names {
		sd := statekit.NewStateDirAt(filepath.Join(s.opts.FactoriesBaseDir, name), name)
		e := FactoryEntry{Name: name}
		e.Owner, _ = sd.ReadOwner()
		e.Current = s.opts.StateDir != nil && s.opts.StateDir.Root() == sd.Root()
		if s.opts.JournalOpener != nil {
			if j, err := s.opts.JournalOpener(name); err == nil {
				if recs, err := j.ListRuns(ctx, 1000); err == nil {
					e.Runs = len(recs)
					for _, r := range recs {
						if r.Active() {
							e.ActiveRuns++
						}
					}
					if len(recs) > 0 {
						t := recs[0].StartedAt
						e.LastRunAt = &t
					}
				}
				j.Close()
			}
		}
		out = append(out, e)
	}
	return out, nil
}

// ---- snapshot / export ----

// Snapshot collects the factory, all tasks (with details) and runs into one value.
func (s *Server) Snapshot(ctx context.Context) (SnapshotData, error) {
	snap := SnapshotData{GeneratedAt: s.now(), Details: map[string]TaskDetail{}}
	var err error
	if snap.Factory, err = s.factoryInfo(ctx); err != nil {
		return snap, err
	}
	if snap.Tasks, err = s.tasks(ctx); err != nil {
		return snap, err
	}
	for _, g := range snap.Tasks.Stages {
		for _, c := range g.Tasks {
			d, err := s.taskDetail(ctx, c.Tracker, c.ID)
			if err != nil {
				return snap, err
			}
			snap.Details[c.Tracker+"/"+c.ID] = d
		}
	}
	if snap.Runs, err = s.runs(ctx); err != nil {
		return snap, err
	}
	if snap.Factories, err = s.factories(ctx); err != nil {
		return snap, err
	}
	return snap, nil
}

// Export writes index.html (snapshot inlined, opens via file://) and data.json into outDir.
func (s *Server) Export(ctx context.Context, outDir string) error {
	snap, err := s.Snapshot(ctx)
	if err != nil {
		return err
	}
	data, err := json.MarshalIndent(snap, "", "  ") // escapes <, >, & so it is safe inside <script>
	if err != nil {
		return err
	}
	page, err := indexHTML()
	if err != nil {
		return err
	}
	inline := append(append([]byte(`<script id="snapshot" type="application/json">`), data...), []byte("</script>")...)
	page = bytes.Replace(page, []byte(snapshotMarker), inline, 1)
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	if err := os.WriteFile(filepath.Join(outDir, "data.json"), data, 0o644); err != nil {
		return err
	}
	return os.WriteFile(filepath.Join(outDir, "index.html"), page, 0o644)
}
