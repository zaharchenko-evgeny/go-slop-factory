package cli_test

import (
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/internal/cli"
)

const instructionsWorkflow = `
stages:
  work: [ready, review, low]
  final: [done]
nodes:
  n:
    agent: bot
    on: [stage.changed]
    when: 'task.stage == "ready"'
    outcomes:
      done-low:
        if: 'task.title == "One"'
        else: done-high
        do:
          - comment.put: { body: "$run.summary" }
          - field.set: { name: Effort, from: "$run.size_estimate", sizes: { S: 50, M: 200 } }
          - pr.request_reviewers: { reviewers: "$run.reviewers" }
          - issue.create: { children: "$run.children" }
          - stage.set: low
      done-high:
        do:
          - stage.set: review
      questions:
        do:
          - comment.put: { body: "$run.questions" }
`

func instructionsFactory(t *testing.T) string {
	return writeTree(t, map[string]string{
		"factory.yaml": `
name: fx
trackers:
  t: { adapter: markdown, path: tasks }
environments:
  main: { tracker: t, repos: [{ name: r, url: /tmp/r, write: true }] }
roles:
  dev:
    prompt: roles/dev.md
    settings:
      ask: { enabled: true, channels: [tracker], wait_timeout: 30m, fallback_outcome: questions }
agents:
  bot: { role: dev, harness: shell }
`,
		"roles/dev.md":  "work\n",
		"tasks/T-1.md":  "---\nid: T-1\ntitle: One\nstage: ready\n---\n",
		"workflow.yaml": instructionsWorkflow,
	})
}

type describedNode struct {
	Outcomes []struct {
		Name    string `json:"name"`
		Command string `json:"command"`
	} `json:"outcomes"`
	Instructions string `json:"instructions"`
}

func describeNode(t *testing.T, dir string) describedNode {
	t.Helper()
	out, errOut, err := runCLI(t, "--json", "-C", dir, "describe", "--node", "n")
	if err != nil {
		t.Fatalf("describe: %v (%s)", err, errOut)
	}
	var d describedNode
	if err := json.Unmarshal([]byte(out), &d); err != nil {
		t.Fatalf("describe JSON: %v\n%s", err, out)
	}
	return d
}

// shellWords splits a generated command the way a POSIX shell splits quoted words.
func shellWords(s string) []string {
	var words []string
	var cur strings.Builder
	var quote rune
	inWord := false
	for _, r := range s {
		switch {
		case quote != 0 && r == quote:
			quote = 0
		case quote != 0:
			cur.WriteRune(r)
		case r == '"' || r == '\'':
			quote, inWord = r, true
		case r == ' ':
			if inWord {
				words = append(words, cur.String())
				cur.Reset()
				inWord = false
			}
		default:
			cur.WriteRune(r)
			inWord = true
		}
	}
	if inWord {
		words = append(words, cur.String())
	}
	return words
}

// TestGeneratedInstructionsMatchTheOutcomeCLI checks that the node instructions of `factory describe`
// and `factory begin` show guards, fallback effects, stage moves and ask guidance, and that every
// generated outcome command runs against the real `factory outcome` with only the FACTORY_* binding.
func TestGeneratedInstructionsMatchTheOutcomeCLI(t *testing.T) {
	dir := instructionsFactory(t)
	t.Setenv("FACTORY_STATE", t.TempDir())
	t.Setenv("FACTORY_ENV", "main")
	t.Setenv("FACTORY_TASK", "T-1")
	t.Setenv("FACTORY_NODE", "n")
	t.Setenv("FACTORY_STAGE", "ready")

	d := describeNode(t, dir)
	for _, want := range []string{
		"launched in stage `ready`",
		"- If `task.title == \"One\"`: effects `comment.put`, `field.set`, `pr.request_reviewers`, `issue.create`, `stage.set`; moves the task to stage `low`.",
		"- Otherwise (the effects of `done-high`): effects `stage.set`; moves the task to stage `review`.",
		"#### `questions`",
		"- Result: effects `comment.put`; no stage move is declared, so the task stays in its stage.",
		"`factory ask tracker \"<question>\" --wait 30m` asks a person",
		"If the wait times out (exit 124), report outcome `questions`: `factory outcome questions --questions \"...\"`.",
	} {
		if !strings.Contains(d.Instructions, want) {
			t.Fatalf("describe instructions missing %q:\n%s", want, d.Instructions)
		}
	}

	for _, o := range d.Outcomes {
		words := shellWords(o.Command)
		if len(words) < 3 || words[0] != "factory" || words[1] != "outcome" || words[2] != o.Name {
			t.Fatalf("outcome %s command %q is not `factory outcome %s ...`", o.Name, o.Command, o.Name)
		}
		if !strings.Contains(d.Instructions, "`"+o.Command+"`") {
			t.Fatalf("instructions lack the command of %s:\n%s", o.Name, d.Instructions)
		}
		args := append([]string{"-C", dir}, words[1:]...)
		if _, errOut, err := runCLI(t, append(args, "--dry-run")...); err != nil {
			t.Fatalf("generated command %q does not run: %v (%s)", o.Command, err, errOut)
		}
	}

	out, _, err := runCLI(t, "--json", "-C", dir, "begin")
	var exitErr *cli.ExitError
	if err != nil && (!errors.As(err, &exitErr) || exitErr.Code != cli.ExitIneligible) {
		t.Fatalf("begin with the FACTORY_* binding only: %v", err)
	}
	var begin struct {
		Instructions string `json:"instructions"`
	}
	if err := json.Unmarshal([]byte(out), &begin); err != nil || begin.Instructions != d.Instructions {
		t.Fatalf("begin instructions differ from describe (err %v):\n%s\n---\n%s", err, begin.Instructions, d.Instructions)
	}

	// An invalid outcome leaves the task unchanged; a valid one without stage.set keeps the stage.
	task := filepath.Join(dir, "tasks", "T-1.md")
	if _, _, err := runCLI(t, "-C", dir, "outcome", "done-low"); !errors.As(err, &exitErr) || exitErr.Code != 2 {
		t.Fatalf("done-low without its flags: got %v, want exit 2", err)
	}
	if _, errOut, err := runCLI(t, append([]string{"-C", dir}, shellWords(`outcome questions --questions "Which repo?"`)...)...); err != nil {
		t.Fatalf("questions: %v (%s)", err, errOut)
	}
	if b, _ := os.ReadFile(task); !strings.Contains(string(b), "stage: ready") || !strings.Contains(string(b), "Which repo?") {
		t.Fatalf("task after an invalid outcome and a stageless one:\n%s", b)
	}

	// Editing the workflow refreshes the instructions: dropping the guard drops its condition and fallback.
	unguarded := strings.Replace(instructionsWorkflow, "        if: 'task.title == \"One\"'\n        else: done-high\n", "", 1)
	if err := os.WriteFile(filepath.Join(dir, "workflow.yaml"), []byte(unguarded), 0o644); err != nil {
		t.Fatal(err)
	}
	if got := describeNode(t, dir).Instructions; strings.Contains(got, "- If `") || strings.Contains(got, "Otherwise") {
		t.Fatalf("instructions kept the removed guard:\n%s", got)
	}
}
