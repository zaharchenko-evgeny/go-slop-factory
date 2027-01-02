package cli

import (
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/ui"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/groupkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// opNewTask has no labels: a label can approve a merge.
type opNewTask struct {
	Title     string   `json:"title"`
	Body      string   `json:"body,omitempty"`
	Stage     string   `json:"stage,omitempty"`
	Key       string   `json:"key,omitempty"`
	BlockedBy []string `json:"blocked_by,omitempty"`
}

func (o *operator) submitTasks(ctx context.Context, in struct {
	Factory     string      `json:"factory"`
	Environment string      `json:"environment"`
	Tasks       []opNewTask `json:"tasks"`
}) (any, error) {
	name, _, err := o.factory(in.Factory)
	if err != nil {
		return nil, err
	}
	if len(in.Tasks) == 0 {
		return nil, errors.New("tasks is empty")
	}
	for i, t := range in.Tasks {
		if strings.TrimSpace(t.Title) == "" {
			return nil, fmt.Errorf("task %d has no title", i+1)
		}
	}
	// As a batch on stdin, a text that starts with @ stays a text and names no file to read.
	batch, err := json.Marshal(in.Tasks)
	if err != nil {
		return nil, err
	}
	args := []string{"task", "submit", "--batch", "-"}
	if in.Environment != "" {
		args = append(args, "--env="+in.Environment)
	}
	var res SubmitResult
	if err := o.run(ctx, &res, string(batch), name, args...); err != nil {
		return nil, err
	}
	out := make([]opTask, 0, len(res.Created))
	for _, c := range res.Created {
		out = append(out, opTask{Factory: name, Ref: c.Tracker + ":" + c.ID, Title: c.Title, Stage: c.Stage, URL: c.URL})
	}
	answer := map[string]any{"created": out}
	var st core.SurfaceStatus
	if err := o.run(ctx, &st, "", name, "status"); err != nil {
		answer["warning"] = "the tasks are created, but the state of the factory cannot be read: " + err.Error()
	} else if !st.Running {
		answer["warning"] = "the tasks are created, but the factory is stopped, so nothing moves until the person starts it"
	}
	return answer, nil
}

func (o *operator) replyToTask(ctx context.Context, in struct {
	opTaskRef
	Text     string `json:"text"`
	Decision string `json:"decision"`
}) (any, error) {
	text := strings.TrimSpace(in.Text)
	if text == "" {
		return nil, errors.New("text is required")
	}
	name, def, before, err := o.show(ctx, in.opTaskRef)
	if err != nil {
		return nil, err
	}
	what, command := "Post this comment in your name:\n\n"+text, []string{"task", "reply", before.Task.Tracker + ":" + before.Task.ID, text}
	args := []string{"task", "reply", "--tracker=" + before.Task.Tracker}
	if in.Decision != "" {
		if err := offered(before, in.Decision); err != nil {
			return nil, err
		}
		what = "Decide: " + in.Decision + "\n\n" + what
		command = append(command, "--decision", in.Decision)
		args = append(args, "--decision="+in.Decision)
	}
	if in.Decision != "" || o.decides(def, before) {
		if err := o.ask(ctx, name, before, what, command...); err != nil {
			return nil, err
		}
	}
	var res struct {
		Comment trackerkit.Comment `json:"comment"`
		Queued  bool               `json:"queued"`
	}
	if err := o.run(ctx, &res, "", name, append(args, "--", before.Task.ID, text)...); err != nil {
		if link := before.Task.URL; strings.HasPrefix(link, "http") {
			err = fmt.Errorf("%w. The person can answer at %s", err, link)
		}
		return nil, o.failed(ctx, name, before, err)
	}
	out, err := o.after(ctx, name, before, "sent")
	if err != nil {
		return nil, err
	}
	out["author"] = res.Comment.Author
	if res.Queued {
		out["note"] = "the answer is in the tracker, and the factory goes on at its next look at it"
	}
	return out, nil
}

// offered checks a decision against the answers that the task waits for.
func offered(v TaskShowView, decision string) error {
	var replies []string
	for _, w := range v.WaitingOn {
		for _, r := range w.Replies {
			replies = append(replies, r.Text)
		}
	}
	switch {
	case len(replies) == 0:
		return errors.New("the task waits for no decision now: leave out decision, or look at the task again")
	case !slices.Contains(replies, decision):
		return fmt.Errorf("the task does not take the decision %q, only: %s", decision, strings.Join(replies, ", "))
	}
	return nil
}

// decides reports whether a comment on the task can do more than answer an open question: choose the
// outcome of a step, or reach a task that asked nothing.
func (o *operator) decides(def core.Definition, v TaskShowView) bool {
	asked := false
	for _, w := range v.WaitingOn {
		if w.Group != "" || len(w.Replies) > 0 {
			return true
		}
		asked = asked || w.Who == ui.WaitPerson && w.How == ui.HowComment
	}
	if !asked {
		return true
	}
	cw, err := core.Compile(def, o.app.Reg)
	return err != nil || groupkit.TakesAnswers(cw, v.Task.Stage)
}

func (o *operator) moveTask(ctx context.Context, in struct {
	opTaskRef
	Stage string `json:"stage"`
}) (any, error) {
	stage := strings.TrimSpace(in.Stage)
	name, def, before, err := o.show(ctx, in.opTaskRef)
	if err != nil {
		return nil, err
	}
	cw, err := core.Compile(def, o.app.Reg)
	if err != nil {
		return nil, err
	}
	if err := validateWorkflowStage(cw, stage); err != nil || stage == "" {
		return nil, cmp.Or(err, errors.New("stage is required"))
	}
	if err := o.ask(ctx, name, before, fmt.Sprintf("Move it from %q to %q.", before.Task.Stage, stage), "task", "stage", before.Task.Tracker+":"+before.Task.ID, stage); err != nil {
		return nil, err
	}
	if err := o.run(ctx, nil, "", name, "task", "stage", "--tracker="+before.Task.Tracker, "--", before.Task.ID, stage); err != nil {
		return nil, o.failed(ctx, name, before, err)
	}
	return o.after(ctx, name, before, "moved")
}

// ask lets the person confirm a change of a task. What they saw has to hold still when they answer.
func (o *operator) ask(ctx context.Context, factory string, v TaskShowView, what string, command ...string) error {
	message := fmt.Sprintf("%s: %s:%s %q is in the stage %q.\n\n%s", factory, v.Task.Tracker, v.Task.ID, v.Task.Title, v.Task.Stage, what)
	if v.PR != nil && v.PR.URL != "" {
		message += "\n\nPull request: " + v.PR.URL
	}
	if err := o.confirmed(ctx, message, factory, command); err != nil {
		return err
	}
	_, _, now, err := o.show(ctx, opTaskRef{Factory: factory, Ref: v.Task.Tracker + ":" + v.Task.ID})
	if err != nil {
		return err
	}
	head := func(v TaskShowView) string {
		if v.PR == nil {
			return ""
		}
		return v.PR.Head
	}
	if now.Task.Stage != v.Task.Stage || !now.Task.StageSince.Equal(v.Task.StageSince) || head(now) != head(v) {
		return fmt.Errorf("nothing was done: while the person decided, the task changed (stage %q, was %q). Show them how it is now and ask again", now.Task.Stage, v.Task.Stage)
	}
	return nil
}

func (o *operator) confirmed(ctx context.Context, message, factory string, command []string) error {
	ok, err := o.confirm(ctx, message)
	if errors.Is(err, errNoElicitation) {
		quoted := make([]string, len(command))
		for i, c := range command {
			quoted[i] = "'" + strings.ReplaceAll(c, "'", `'\''`) + "'"
		}
		return fmt.Errorf("nothing was done: %w. They can run it themselves: factory -F '%s' %s", err, factory, strings.Join(quoted, " "))
	}
	if err != nil {
		return err
	}
	if !ok {
		return errors.New("nothing was done: the person did not confirm it. Ask them what they want instead")
	}
	return nil
}

// failed adds what did happen to the task: a command can fail after its change, in an effect that follows.
func (o *operator) failed(ctx context.Context, factory string, before TaskShowView, err error) error {
	_, _, now, readErr := o.show(ctx, opTaskRef{Factory: factory, Ref: before.Task.Tracker + ":" + before.Task.ID})
	switch {
	case readErr != nil:
		return fmt.Errorf("%w. Look at the task before you try again: it may have changed", err)
	case len(now.Comments) > len(before.Comments) || now.Task.Stage != before.Task.Stage:
		return fmt.Errorf("the change was made, do not repeat it: the task is in the stage %q now. What follows from it failed: %w", now.Task.Stage, err)
	}
	return err
}

// after returns what a task waits for now. The change is made, so a failure to read it is no error.
func (o *operator) after(ctx context.Context, factory string, before TaskShowView, done string) (map[string]any, error) {
	out := map[string]any{"done": done}
	_, _, now, err := o.show(ctx, opTaskRef{Factory: factory, Ref: before.Task.Tracker + ":" + before.Task.ID})
	if err != nil {
		out["note"] = "the task cannot be read now: " + err.Error()
		return out, nil
	}
	out["task"] = opTaskOfView(factory, now)
	return out, nil
}

func (o *operator) controlFactory(ctx context.Context, in struct {
	Factory string `json:"factory"`
	Action  string `json:"action"`
	Reason  string `json:"reason"`
}) (any, error) {
	name, _, err := o.factory(in.Factory)
	if err != nil {
		return nil, err
	}
	var d cliFactoryDescription
	if err := o.run(ctx, &d, "", name, "describe"); err != nil {
		return nil, err
	}
	command := []string{in.Action}
	effect := ""
	switch in.Action {
	case "start":
		effect = "Start the factory. Its agents go on with the open tasks."
		if d.Capabilities.Executor && !d.Capabilities.Remote {
			command = append(command, "--background")
		}
	case "stop":
		effect = "Stop the factory. Nothing moves until it starts again."
	case "halt":
		effect = "Halt the factory: it changes nothing outside until it is resumed."
		if in.Reason != "" {
			command = append(command, "--reason="+in.Reason)
		}
	case "resume":
		effect = "Resume the halted factory."
	default:
		return nil, fmt.Errorf("unknown action %q, choose start, stop, halt or resume", in.Action)
	}
	if (in.Action == "halt" || in.Action == "resume") && !d.Capabilities.Halt {
		return nil, fmt.Errorf("the surface %q has no %s", d.Surface, in.Action)
	}
	var st core.SurfaceStatus
	if err := o.run(ctx, &st, "", name, "status"); err != nil {
		return nil, err
	}
	message := fmt.Sprintf("%s on the surface %q, running: %t, active runs: %d.\n\n%s", name, d.Surface, st.Running, st.ActiveRuns, effect)
	if err := o.confirmed(ctx, message, name, command); err != nil {
		return nil, err
	}
	if err := o.run(ctx, nil, "", name, command...); err != nil {
		return nil, err
	}
	if err := o.run(ctx, &st, "", name, "status"); err != nil {
		return nil, err
	}
	answer := map[string]any{"factory": name, "status": st}
	if in.Action == "stop" && st.Running {
		answer["note"] = "the stop is accepted, and the factory is still shutting down"
	}
	return answer, nil
}
