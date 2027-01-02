package cli

import (
	"bytes"
	"cmp"
	"context"
	_ "embed"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"os/signal"
	"slices"
	"strings"
	"syscall"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/ui"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

// operatorInstructions reach the model through the client when it connects.
//
//go:embed mcp_operator.md
var operatorInstructions string

const (
	operatorWatchMinutes    = 10
	operatorWatchMaxMinutes = 25 // Claude Code gives up on a silent stdio server after 30
	operatorComments        = 20
	operatorRuns            = 10
)

// operator serves the tools of the agent that a person talks to. Every tool runs the command of the CLI,
// so it works where the state of a factory is somewhere else, too. What decides something in the name of
// the person goes through confirm.
type operator struct {
	app     *App
	surface string
	only    []string
	cursor  string
	confirm func(ctx context.Context, message string) (bool, error)
}

func (a *App) serveOperator(ctx context.Context, c invocation, only []string, cursor string) error {
	if os.Getenv(runtimekit.EnvRunID) != "" {
		return &ExitError{Code: 2, Err: errors.New("an agent in a run cannot operate the factory: use `factory mcp` without --operator")}
	}
	if c.factory != "" {
		only = append(only, c.factory)
	}
	if _, err := a.overviewRecords(c.dir, "", only); err != nil {
		return err
	}
	ctx, stop := signal.NotifyContext(ctx, syscall.SIGINT, syscall.SIGTERM)
	defer stop()
	srv := &mcpServer{instructions: operatorInstructions}
	op := &operator{app: a, surface: c.surface, only: only, cursor: cursor, confirm: srv.confirm}
	srv.tools = op.tools()
	if err := srv.serve(ctx, a.Stdin, a.Stdout); err != nil && ctx.Err() == nil {
		return err
	}
	return nil
}

// run runs one command of the CLI and decodes its JSON into v, which may be nil.
func (o *operator) run(ctx context.Context, v any, stdin, factory string, args ...string) error {
	global := []string{"--json"}
	if factory != "" {
		global = append(global, "-F", factory)
	}
	if o.surface != "" {
		global = append(global, "--surface", o.surface)
	}
	var out, errOut bytes.Buffer
	sub := *o.app
	sub.Stdin, sub.Stdout, sub.Stderr = strings.NewReader(stdin), &out, &errOut
	if err := sub.Run(ctx, append(global, args...)); err != nil {
		var exit *ExitError
		if errors.As(err, &exit) && exit.Err == nil && errOut.Len() > 0 { // a forwarded command says why on stderr
			return errors.New(strings.TrimSpace(errOut.String()))
		}
		return err
	}
	switch v := v.(type) {
	case nil:
		return nil
	case *bytes.Buffer:
		_, err := io.Copy(v, &out)
		return err
	}
	if err := json.Unmarshal(out.Bytes(), v); err != nil {
		return fmt.Errorf("parse the answer of factory %s: %w", args[0], err)
	}
	return nil
}

func (o *operator) overview(ctx context.Context) (ui.Overview, error) {
	args := []string{"overview"}
	for _, name := range o.only {
		args = append(args, "--only", name)
	}
	var ov ui.Overview
	err := o.run(ctx, &ov, "", "", args...)
	return ov, err
}

// factory checks a name against what the server may operate. An empty one is the only factory there is.
func (o *operator) factory(name string) (string, core.Definition, error) {
	records, err := o.app.overviewRecords("", "", o.only)
	if err != nil {
		return "", core.Definition{}, err
	}
	names := make([]string, 0, len(records))
	for _, r := range records {
		if r.Name == name || name == "" && len(records) == 1 {
			def, err := o.app.loadRunning(r.Dir)
			return r.Name, def, err
		}
		names = append(names, r.Name)
	}
	slices.Sort(names)
	if len(names) == 0 {
		return "", core.Definition{}, errors.New("no factory is registered: the person has to run `factory registry add <dir>`")
	}
	return "", core.Definition{}, fmt.Errorf("unknown factory %q, choose one of: %s", name, strings.Join(names, ", "))
}

// opFactory is a factory as the agent needs it to choose one and to fill in a task.
type opFactory struct {
	Name         string          `json:"name"`
	Description  string          `json:"description,omitempty"`
	Surface      string          `json:"surface"`
	Running      bool            `json:"running"`
	Detail       string          `json:"detail,omitempty"`
	Tasks        int             `json:"tasks"`
	Overdue      int             `json:"overdue"`
	Error        string          `json:"error,omitempty"`
	Environments []opEnvironment `json:"environments"`
	EntryStage   string          `json:"entry_stage,omitempty"` // where a task starts that names no stage
	Stages       []opStage       `json:"stages"`
	CanReply     []string        `json:"can_reply"` // the trackers that take an answer of this server
	Role         string          `json:"operator_role,omitempty"`
}

// opEnvironment is a project of a factory.
type opEnvironment struct {
	Name        string   `json:"name"`
	Description string   `json:"description,omitempty"`
	Repos       []string `json:"repos,omitempty"`
}

type opStage struct {
	Name string `json:"name"`
	Kind string `json:"kind"`
	Step string `json:"step,omitempty"`
}

func (o *operator) listFactories(ctx context.Context, _ struct{}) (any, error) {
	ov, err := o.overview(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]opFactory, 0, len(ov.Factories))
	for _, f := range ov.Factories {
		row := opFactory{Name: f.Name, Description: f.Description, Surface: f.Surface, Running: f.Status.Running, Detail: f.Status.Detail,
			Tasks: f.Tasks.Total, Overdue: f.Tasks.Overdue, Error: failureOf(f), Environments: []opEnvironment{}, Stages: []opStage{}, CanReply: []string{}}
		var d cliFactoryDescription
		if err := o.run(ctx, &d, "", f.Name, "describe"); err != nil {
			row.Error = strings.TrimPrefix(row.Error+"; "+err.Error(), "; ")
		}
		row.EntryStage, row.Role = d.DefaultEntryStage, d.OperatorRole
		for _, e := range d.Environments {
			row.Environments = append(row.Environments, opEnvironment{Name: e.Name, Description: e.Description, Repos: e.Repos})
		}
		for _, s := range d.Stages {
			row.Stages = append(row.Stages, opStage{Name: s.Name, Kind: s.Kind, Step: s.Owner})
		}
		for _, t := range d.Trackers {
			if t.CanCLIReply {
				row.CanReply = append(row.CanReply, t.Name)
			}
		}
		out = append(out, row)
	}
	return map[string]any{"factories": out}, nil
}

func failureOf(f ui.FactorySummary) string {
	return cmp.Or(f.Error, strings.Join(f.Tasks.Errors, "; "))
}

// opTask is one row of a list of tasks.
type opTask struct {
	Factory     string    `json:"factory"`
	Ref         string    `json:"ref"`
	Title       string    `json:"title"`
	Stage       string    `json:"stage"`
	Environment string    `json:"environment,omitempty"`
	Overdue     bool      `json:"overdue,omitempty"`
	WaitingOn   []ui.Wait `json:"waiting_on,omitempty"`
	URL         string    `json:"url,omitempty"`
	PullRequest string    `json:"pull_request,omitempty"`
}

func opTaskOf(factory string, t ui.TaskCard) opTask {
	row := opTask{Factory: factory, Ref: t.Tracker + ":" + t.ID, Title: t.Title, Stage: t.Stage, Environment: t.Environment, Overdue: t.Overdue, WaitingOn: t.WaitingOn, URL: t.URL}
	if t.PR != nil {
		row.PullRequest = t.PR.URL
	}
	return row
}

func (o *operator) listTasks(ctx context.Context, in struct {
	Factory string `json:"factory"`
}) (any, error) {
	ov, err := o.overview(ctx)
	if err != nil {
		return nil, err
	}
	tasks, problems := []opTask{}, []string{}
	known := in.Factory == ""
	for _, f := range ov.Factories {
		if in.Factory != "" && f.Name != in.Factory {
			continue
		}
		known = true
		if e := failureOf(f); e != "" {
			problems = append(problems, f.Name+": "+e)
		} else if !f.Status.Running {
			problems = append(problems, f.Name+": it is stopped, so nothing moves")
		}
		for _, g := range f.Tasks.Stages {
			for _, t := range g.Tasks {
				tasks = append(tasks, opTaskOf(f.Name, t))
			}
		}
	}
	if !known {
		_, _, err := o.factory(in.Factory)
		return nil, err
	}
	return map[string]any{"tasks": tasks, "problems": problems}, nil
}

// opTaskDetail is one task in full.
type opTaskDetail struct {
	opTask
	Body            string           `json:"body,omitempty"`
	PR              *vcs.PRFacts     `json:"pr,omitempty"`
	Blockers        []TaskEdge       `json:"blockers,omitempty"`
	Children        []TaskEdge       `json:"children,omitempty"`
	Comments        []map[string]any `json:"comments,omitempty"`
	CommentsOmitted int              `json:"older_comments_omitted,omitempty"`
	Runs            []map[string]any `json:"runs,omitempty"`
	RunsOmitted     int              `json:"other_runs_omitted,omitempty"`
}

type opTaskRef struct {
	Factory string `json:"factory"`
	Ref     string `json:"ref"`
}

// show reads one task. The factory in the result is the name that the other commands take.
func (o *operator) show(ctx context.Context, in opTaskRef) (string, core.Definition, TaskShowView, error) {
	var view TaskShowView
	name, def, err := o.factory(in.Factory)
	if err != nil {
		return name, def, view, err
	}
	if strings.TrimSpace(in.Ref) == "" {
		return name, def, view, errors.New("ref is required, such as local:T-1")
	}
	err = o.run(ctx, &view, "", name, "task", "show", "--", in.Ref)
	return name, def, view, err
}

func (o *operator) showTask(ctx context.Context, in opTaskRef) (any, error) {
	name, _, v, err := o.show(ctx, in)
	if err != nil {
		return nil, err
	}
	d := opTaskDetail{opTask: opTaskOfView(name, v), Body: v.Body, PR: v.PR, Blockers: v.Blockers, Children: v.Children}
	d.CommentsOmitted = max(0, len(v.Comments)-operatorComments)
	for _, c := range v.Comments[d.CommentsOmitted:] {
		d.Comments = append(d.Comments, map[string]any{"author": c.Author, "factory": c.IsBot, "at": c.CreatedAt, "text": ui.PlainText(c.Body)})
	}
	d.RunsOmitted = max(0, len(v.Runs)-operatorRuns)
	for _, r := range v.Runs[:min(operatorRuns, len(v.Runs))] {
		d.Runs = append(d.Runs, map[string]any{"run_id": r.RunID, "step": r.Node, "agent": r.Agent, "state": r.State, "outcome": r.Outcome, "note": r.Note, "started_at": r.StartedAt, "finished_at": r.FinishedAt})
	}
	return d, nil
}

func opTaskOfView(factory string, v TaskShowView) opTask {
	row := opTask{Factory: factory, Ref: v.Task.Tracker + ":" + v.Task.ID, Title: v.Task.Title, Stage: v.Task.Stage, WaitingOn: v.WaitingOn, URL: v.Task.URL}
	if v.PR != nil {
		row.PullRequest = v.PR.URL
	}
	return row
}
