package cli

import (
	"context"
	"errors"
	"flag"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"sort"
	"strconv"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/ui"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

func (a *App) cmdTaskShow(ctx context.Context, dir, surfaceOverride string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("task show", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	envName := fs.String("env", "", "environment name")
	trackerName := fs.String("tracker", "", "tracker name")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	if fs.NArg() < 1 {
		return &ExitError{Code: 2, Err: errors.New("usage: factory task show <ref> [--env E] [--tracker TR]")}
	}
	f, err := a.openFactory(ctx, dir, surfaceOverride)
	if err != nil {
		return err
	}
	defer f.Close(ctx)
	ref := parseTaskRef(cleanIssueRef(fs.Arg(0)), *trackerName)
	envResolved, ref, err := bindTask(ctx, f.Engine, *envName, ref)
	if err != nil {
		return err
	}
	detail, err := f.Reader().TaskDetail(ctx, ref.Tracker, ref.ID)
	if err != nil {
		return err
	}
	view := TaskShowView{TaskDetail: detail}
	if tr, ok := f.Engine.Tracker(ref.Tracker); ok {
		info := trackerkit.ReadTaskData(detail.Task)
		view.Blockers = taskEdges(ctx, tr, info.Blockers)
		view.Children = taskEdges(ctx, tr, info.Children)
	}
	envSpec := f.Def.Factory.Environments[envResolved]
	if wrs := envSpec.WriteRepos(); len(wrs) > 0 {
		view.Branch = vcs.CanonicalBranch(f.Engine.Workflow().Definition, envResolved, detail.Task)
		if f.StateDir != nil {
			if lease, ok, err := f.StateDir.GetLease(ref.Tracker, ref.ID); err == nil && ok && lease.WorkDir != "" {
				view.WorkDir = lease.WorkDir
			} else if f.Workspaces != nil {
				candidate := f.Workspaces.RunRoot(f.Def.Factory.Name, f.Workspaces.LocalRunID(ref.ID))
				if len(wrs) == 1 {
					candidate = filepath.Join(candidate, wrs[0].Name)
				}
				if st, err := os.Stat(candidate); err == nil && st.IsDir() {
					view.WorkDir = candidate
				}
			}
		}
	}
	if jsonOut {
		return writeJSON(a.Stdout, view)
	}
	writeTaskShowText(a.Stdout, view)
	return nil
}

// taskEdges resolves each ref to its open or closed state; an unreadable ref is missing.
func taskEdges(ctx context.Context, tr core.Tracker, ids []string) []TaskEdge {
	out := make([]TaskEdge, 0, len(ids))
	for _, id := range ids {
		e := TaskEdge{ID: id}
		if f, err := tr.ReadTask(ctx, core.TaskRef{Tracker: tr.Name(), ID: id}); err != nil {
			e.Missing = true
		} else {
			e.Closed = f.Closed
		}
		out = append(out, e)
	}
	return out
}

func formatEdges(edges []TaskEdge) string {
	parts := make([]string, 0, len(edges))
	for _, e := range edges {
		state := "open"
		switch {
		case e.Missing:
			state = "missing"
		case e.Closed:
			state = "closed"
		}
		parts = append(parts, e.ID+" ("+state+")")
	}
	return strings.Join(parts, ", ")
}

// waitLine is one wait as a line of text.
func waitLine(w ui.Wait) string {
	parts := []string{w.Who}
	add := func(name, value string) {
		if value != "" {
			parts = append(parts, name+"="+value)
		}
	}
	add("how", w.How)
	add("node", w.Node)
	add("group", w.Group)
	add("run", w.RunID)
	if w.Who == ui.WaitCondition {
		add("condition", w.Condition)
	}
	if w.Question != "" {
		parts = append(parts, strconv.Quote(w.Question))
	}
	replies := make([]string, 0, len(w.Replies))
	for _, r := range w.Replies {
		replies = append(replies, r.Text)
	}
	add("replies", strings.Join(replies, "|"))
	return strings.Join(parts, " ")
}

func writeTaskShowText(w io.Writer, view TaskShowView) {
	fmt.Fprintf(w, "%s:%s stage=%s branch=%s %s\n", view.Task.Tracker, view.Task.ID, view.Task.Stage, view.Branch, view.Task.Title)
	if len(view.Labels) > 0 {
		fmt.Fprintf(w, "labels: %s\n", strings.Join(view.Labels, ", "))
	}
	if len(view.Task.Fields) > 0 {
		keys := make([]string, 0, len(view.Task.Fields))
		for k := range view.Task.Fields {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		pairs := make([]string, 0, len(keys))
		for _, k := range keys {
			pairs = append(pairs, k+"="+view.Task.Fields[k])
		}
		fmt.Fprintf(w, "fields: %s\n", strings.Join(pairs, " "))
	}
	for _, wait := range view.WaitingOn {
		fmt.Fprintf(w, "waiting on: %s\n", waitLine(wait))
	}
	if view.PR != nil && view.PR.URL != "" {
		fmt.Fprintf(w, "pr: %s (ci=%s)\n", view.PR.URL, view.PR.CI)
	}
	if len(view.Blockers) > 0 {
		fmt.Fprintf(w, "blockers: %s\n", formatEdges(view.Blockers))
	}
	if len(view.Children) > 0 {
		fmt.Fprintf(w, "children: %s\n", formatEdges(view.Children))
	}
	if len(view.Runs) > 0 {
		var inTok, outTok, cacheTok int64
		var cost float64
		for _, r := range view.Runs {
			inTok += r.Usage.InputTokens
			outTok += r.Usage.OutputTokens
			cacheTok += r.Usage.CacheTokens
			cost += r.Usage.CostUSD
		}
		fmt.Fprintf(w, "runs: %d", len(view.Runs))
		if inTok > 0 || outTok > 0 || cacheTok > 0 {
			fmt.Fprintf(w, " (in=%d out=%d cache=%d)", inTok, outTok, cacheTok)
		}
		if cost > 0 {
			fmt.Fprintf(w, " cost=$%.4f", cost)
		}
		fmt.Fprintln(w)
	}
	if strings.TrimSpace(view.Body) != "" {
		fmt.Fprintf(w, "\n%s\n", strings.TrimSpace(view.Body))
	}
	if len(view.Comments) > 0 {
		fmt.Fprintln(w, "\ncomments:")
		for _, c := range view.Comments {
			role := "human"
			if c.IsBot {
				role = "bot"
			}
			who := c.Author
			if who == "" {
				who = role
			}
			fmt.Fprintf(w, "  [%s %s (%s)] %s\n", c.ID, who, role, strings.TrimSpace(c.Body))
		}
	}
}
