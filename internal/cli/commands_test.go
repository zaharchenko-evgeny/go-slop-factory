package cli

import (
	"bytes"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// Every command has a handler and a placement, and the usage text names it.
func TestEveryCommandHasHandlerPlacementAndUsage(t *testing.T) {
	var out bytes.Buffer
	(&App{Stdout: &out}).printUsage()
	for name, c := range commands() {
		if c.run == nil || c.place == nil {
			t.Errorf("command %q lacks a handler or placement", name)
		}
		if !strings.HasPrefix(name, "-") && name != "help" && !strings.Contains(out.String(), "\n  "+name) {
			t.Errorf("usage does not mention command %q", name)
		}
	}
}

func TestCommandPlacements(t *testing.T) {
	app := &App{}
	for _, tc := range []struct {
		name string
		args []string
		want Placement
	}{
		{"help", nil, PlaceLaptop},
		{"plugins", nil, PlaceLaptop}, {"init", nil, PlaceLaptop}, {"skills", nil, PlaceLaptop},
		{"registry", nil, PlaceLaptop}, {"describe", nil, PlaceLaptop}, {"validate", nil, PlaceLaptop},
		{"doctor", nil, PlaceLaptop}, {"deploy", nil, PlaceLaptop}, {"undeploy", nil, PlaceLaptop},
		{"start", nil, PlaceLaptop}, {"stop", nil, PlaceLaptop}, {"status", nil, PlaceLaptop},
		{"overview", nil, PlaceLaptop}, {"watch", nil, PlaceLaptop}, {"eval", nil, PlaceLaptop},
		{"ui", nil, PlaceLaptop}, {"ui", []string{"--export", "d"}, PlaceState},
		{"task", []string{"open", "T-1"}, PlaceLaptop}, {"task", nil, PlaceLaptop},
		{"task", []string{"show", "T-1"}, PlaceState}, {"task", []string{"handback", "T-1"}, PlaceLaptop},
		{"run", nil, PlaceState}, {"tick", nil, PlaceState}, {"reconcile", nil, PlaceState},
		{"halt", nil, PlaceState}, {"resume", nil, PlaceState}, {"replay", nil, PlaceState},
		{"analyze", nil, PlaceState}, {"logs", nil, PlaceState},
		{"trigger", []string{"h"}, PlaceState},
		{"trigger", []string{"h", "--url", "http://x"}, PlaceLaptop},
		{"trigger", []string{"h", "--url=http://x", "--local"}, PlaceLaptop},
		{"outcome", []string{"done"}, PlaceState},
		{"tui", nil, PlaceLaptop}, // no terminal in a test
		{"begin", nil, PlaceAgent}, {"script", nil, PlaceAgent}, {"ask", nil, PlaceAgent}, {"mcp", nil, PlaceAgent},
		{"setup", nil, PlaceAgent},
	} {
		c, ok := commands()[tc.name]
		if !ok {
			t.Errorf("no command %q", tc.name)
			continue
		}
		if got := c.place(app, tc.args); got != tc.want {
			t.Errorf("%s %v: placement %v, want %v", tc.name, tc.args, got, tc.want)
		}
	}
}

func TestOutcomeInsideARunStaysWithTheAgent(t *testing.T) {
	t.Setenv("FACTORY_RUN_ID", "run-1")
	if got := commands()["outcome"].place(&App{}, []string{"done"}); got != PlaceAgent {
		t.Fatalf("placement %v, want agent", got)
	}
}

func TestTriggerStaysHereWhenAWebhookURLIsExported(t *testing.T) {
	t.Setenv("FACTORY_WEBHOOK_URL", "http://hook")
	c := commands()["trigger"]
	if got := c.place(&App{}, []string{"h"}); got != PlaceLaptop {
		t.Errorf("env URL: %v", got)
	}
	if got := c.place(&App{}, []string{"h", "--local"}); got != PlaceState {
		t.Errorf("--local: %v", got)
	}
}

func TestExpandValueInlinesLaptopFiles(t *testing.T) {
	dir := t.TempDir()
	write := func(name, text string) string {
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
		return p
	}
	obj := write("obj.json", "{\n  \"a\": [1, 2]\n}\n")
	at := write("at.txt", "@leading")
	for _, tc := range []struct {
		kind    flagKind
		val     string
		want    string
		wantErr bool
	}{
		{kindJSONFile, obj, `{"a":[1,2]}`, false},
		{kindJSON, "@" + obj, `{"a":[1,2]}`, false},
		{kindJSON, obj, `{"a":[1,2]}`, false},
		{kindJSON, `{"inline":true}`, `{"inline":true}`, false},
		{kindField, "k=@" + obj, "k={\n  \"a\": [1, 2]\n}\n", false},
		{kindField, "k=v", "k=v", false},
		{kindText, "plain", "plain", false},
		{kindText, "@" + at, "", true},
		{kindText, "@alice, is it safe?", "@alice, is it safe?", false},
		{kindField, "k=@alice, is it safe?", "k=@alice, is it safe?", false},
		{kindText, "@" + write("two words.txt", "@alice, is it safe?"), "@alice, is it safe?", false},
		{kindText, "@" + filepath.Join(dir, "missing"), "", true},
		{kindJSONFile, write("str.json", `"x"`), `"x"`, false},
		{kindJSONFile, write("bad.json", `{`), "", true},
	} {
		got, err := expandValue(tc.kind, "f", tc.val)
		if (err != nil) != tc.wantErr || got != tc.want {
			t.Errorf("expandValue(%v, %q) = %q, %v; want %q, err %v", tc.kind, tc.val, got, err, tc.want, tc.wantErr)
		}
	}
}
