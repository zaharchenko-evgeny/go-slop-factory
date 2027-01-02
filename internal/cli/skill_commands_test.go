package cli

import (
	"context"
	"regexp"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/internal/embedded"
)

// The orchestrator skill turns what the user wants into commands, so it has to know all of them.
func TestOrchestratorSkillDescribesEveryCommand(t *testing.T) {
	files, err := embedded.SkillFiles()
	if err != nil {
		t.Fatal(err)
	}
	_, table, ok := strings.Cut(string(files["factory-orchestrator/SKILL.md"]), "## 7. Every command\n")
	if !ok {
		t.Fatal("the skill has no section with every command")
	}
	table, _, _ = strings.Cut(table, "\n## ")
	subcommands := map[string][]string{"registry": {"list", "add", "remove"}, "eval": {"export", "run", "compare"}, "skills": {"install"}}
	usage := (&App{}).cmdTask(context.Background(), "", "", nil, false).Error()
	_, usage, _ = strings.Cut(usage, "<")
	usage, _, _ = strings.Cut(usage, ">")
	subcommands["task"] = strings.Split(usage, "|")
	if len(subcommands["task"]) < 11 {
		t.Fatalf("subcommands of task: %q", usage)
	}
	for name := range commands() {
		if strings.HasPrefix(name, "-") {
			continue
		}
		want := []string{name}
		if subs := subcommands[name]; subs != nil {
			want = nil
			for _, sub := range subs {
				want = append(want, name+" "+sub)
			}
		}
		for _, w := range want {
			if !regexp.MustCompile("`" + w + "[ `]").MatchString(table) {
				t.Errorf("the skill does not describe %q", w)
			}
		}
	}
}
