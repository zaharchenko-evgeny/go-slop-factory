package trackerkit

import (
	"context"
	"fmt"
	"sort"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// GraphProblem kinds reported by CheckGraph.
const (
	GraphCycle    = "cycle"    // open tasks block each other in a loop
	GraphDangling = "dangling" // a blocker ref that no task answers
	GraphStalled  = "stalled"  // every blocker is closed but the task still waits
)

// GraphProblem is one broken dependency edge or stalled gate in one tracker's task graph.
type GraphProblem struct {
	Kind    string `json:"kind"`
	Tracker string `json:"tracker"`
	Task    string `json:"task"`
	Detail  string `json:"detail"`
}

// graphNode is one open task's view for CheckGraph.
type graphNode struct {
	info   TaskInfo
	stage  string
	closed bool
}

// CheckGraph reports cycles among open tasks, blocker refs that do not resolve, and tasks in a
// waiting stage whose blockers are all closed. refs come from Tracker.ListActive, waiting holds the
// workflow's waiting stage names; the check reads only through the tracker.
func CheckGraph(ctx context.Context, tr core.Tracker, refs []core.TaskRef, waiting map[string]bool) ([]GraphProblem, error) {
	nodes := make(map[string]graphNode, len(refs))
	var problems []GraphProblem
	for _, ref := range refs {
		f, err := tr.ReadTask(ctx, ref)
		if err != nil {
			// The read itself fails when a blocker ref does not resolve (github), but the facts
			// parsed before that still name the edges, so the dangling check below can report them.
			if info := ReadTaskData(f); len(info.Blockers) > 0 {
				nodes[ref.ID] = graphNode{info: info, stage: f.Stage, closed: f.Closed}
			}
			continue
		}
		nodes[ref.ID] = graphNode{info: ReadTaskData(f), stage: f.Stage, closed: f.Closed}
	}

	// A blocker outside the active set is either closed (fine) or gone (dangling).
	type state struct{ closed, exists bool }
	seen := map[string]state{}
	lookup := func(id string) state {
		if n, ok := nodes[id]; ok {
			return state{closed: n.closed, exists: true}
		}
		if s, ok := seen[id]; ok {
			return s
		}
		s := state{}
		if f, err := tr.ReadTask(ctx, core.TaskRef{Tracker: tr.Name(), ID: id}); err == nil {
			s = state{closed: f.Closed, exists: true}
		}
		seen[id] = s
		return s
	}

	ids := make([]string, 0, len(nodes))
	for id := range nodes {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		n := nodes[id]
		for _, blocker := range n.info.Blockers {
			if !lookup(blocker).exists {
				problems = append(problems, GraphProblem{
					Kind: GraphDangling, Tracker: tr.Name(), Task: id,
					Detail: fmt.Sprintf("blocker %s does not exist", blocker),
				})
			}
		}
		if waiting[n.stage] && len(n.info.Blockers) > 0 && n.info.BlockersClosed {
			problems = append(problems, GraphProblem{
				Kind: GraphStalled, Tracker: tr.Name(), Task: id,
				Detail: fmt.Sprintf("all blockers are closed but the task is still in waiting stage %q", n.stage),
			})
		}
	}

	problems = append(problems, cycles(tr.Name(), nodes, ids)...)
	return problems, nil
}

// cycles returns one problem per dependency loop among nodes, explored from ids.
func cycles(tracker string, nodes map[string]graphNode, ids []string) []GraphProblem {
	const grey, black = 1, 2
	color := map[string]int{}
	reported := map[string]bool{}
	var path []string
	var problems []GraphProblem
	var visit func(id string)
	visit = func(id string) {
		switch color[id] {
		case black:
			return
		case grey:
			start := 0
			for i, p := range path {
				if p == id {
					start = i
					break
				}
			}
			loop := append([]string(nil), path[start:]...)
			key := append([]string(nil), loop...)
			sort.Strings(key)
			if name := strings.Join(key, ","); !reported[name] {
				reported[name] = true
				problems = append(problems, GraphProblem{
					Kind: GraphCycle, Tracker: tracker, Task: id,
					Detail: "dependency cycle: " + strings.Join(append(loop, id), " -> "),
				})
			}
			return
		}
		color[id] = grey
		path = append(path, id)
		blockers := append([]string(nil), nodes[id].info.Blockers...)
		sort.Strings(blockers)
		for _, b := range blockers {
			if _, ok := nodes[b]; ok {
				visit(b)
			}
		}
		path = path[:len(path)-1]
		color[id] = black
	}
	for _, id := range ids {
		visit(id)
	}
	return problems
}
