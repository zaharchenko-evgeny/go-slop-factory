package agents

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

func commandSpec(t *testing.T, settings map[string]any) runtimekit.AgentRunSpec {
	spec := baseSpec(t)
	spec.Settings = settings
	return spec
}

func TestCommandBuildsFullSettings(t *testing.T) {
	spec := commandSpec(t, map[string]any{
		"binary": "mycli",
		"args": []any{
			"run", []any{"--model", "{model}"}, []any{"--effort", "{reasoning}"},
			"--prompt={prompt}", "--file", "{prompt_file}", `{"run":"{run_id}"}`, "{node}@{out_dir}", "--skills={skills_dir}",
		},
		"stdin": true,
	})
	cmd, err := command{}.BuildCommand(spec)
	if err != nil {
		t.Fatalf("BuildCommand: %v", err)
	}
	want := []string{"run", "--model", "claude-sonnet-5-5", "--effort", "high", "--prompt=do the thing",
		"--file", "/tmp/prompt.md", `{"run":"run-1"}`, "implement@/tmp/out", "--skills=/tmp/skills"}
	if cmd.Binary != "mycli" || !slices.Equal(cmd.Args, want) {
		t.Fatalf("command = %s %q, want args %q", cmd.Binary, cmd.Args, want)
	}
	if cmd.PromptFile != "/tmp/prompt.md" || cmd.WorkDir != "/tmp/work" || cmd.Env["FACTORY_OUT"] != "/tmp/out" {
		t.Fatalf("PromptFile/WorkDir/Env = %q/%q/%v", cmd.PromptFile, cmd.WorkDir, cmd.Env)
	}
}

func TestCommandDropsEmptyOptionalGroups(t *testing.T) {
	spec := commandSpec(t, map[string]any{
		"binary": "mycli",
		"args":   []any{"run", []any{"--model", "{model}"}, []any{"--effort", "{reasoning}"}, []any{"--mcp-config", "{mcp_config}"}},
	})
	spec.Model = ""
	cmd, err := command{}.BuildCommand(spec)
	if err != nil {
		t.Fatalf("BuildCommand: %v", err)
	}
	if want := []string{"run", "--effort", "high"}; !slices.Equal(cmd.Args, want) {
		t.Fatalf("Args = %q, want %q", cmd.Args, want)
	}
	if cmd.PromptFile != "" {
		t.Fatalf("PromptFile = %q, want empty without stdin", cmd.PromptFile)
	}
}

func TestCommandRejectsBadSettings(t *testing.T) {
	tests := []struct {
		name     string
		settings map[string]any
		want     string
	}{
		{"missing binary", map[string]any{"args": []any{"x"}}, "settings.binary is required"},
		{"unknown placeholder", map[string]any{"binary": "b", "args": []any{[]any{"--m", "{modle}"}}}, "unknown placeholder {modle}"},
		{"bad arg type", map[string]any{"binary": "b", "args": []any{3}}, "settings.args[0]"},
		{"args not list", map[string]any{"binary": "b", "args": "--bad"}, "settings.args"},
		{"bad env type", map[string]any{"binary": "b", "env": "FOO=bar"}, "settings.env"},
		{"bad session regex", map[string]any{"binary": "b", "session_regex": "("}, "settings.session_regex"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			_, err := command{}.BuildCommand(commandSpec(t, tt.settings))
			if err == nil || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("err = %v, want it to contain %q", err, tt.want)
			}
		})
	}
}

func TestCommandWritesMCPConfigWhenFormatSet(t *testing.T) {
	settings := map[string]any{
		"binary": "mycli", "mcp_format": "typed",
		"args": []any{[]any{"--mcp-config", "{mcp_config}"}},
	}
	spec := commandSpec(t, settings)
	spec.MCPs = map[string]core.LocalMCPBinding{"docs": {URL: "https://example.com/mcp"}}
	cmd, err := command{}.BuildCommand(spec)
	if err != nil {
		t.Fatalf("BuildCommand: %v", err)
	}
	if cmd.ConfigFile == "" || filepath.Dir(cmd.ConfigFile) != spec.ConfigDir {
		t.Fatalf("ConfigFile = %q, want a file in %s", cmd.ConfigFile, spec.ConfigDir)
	}
	if !slices.Equal(cmd.Args, []string{"--mcp-config", cmd.ConfigFile}) {
		t.Fatalf("Args = %q", cmd.Args)
	}
	if data, err := os.ReadFile(cmd.ConfigFile); err != nil || !strings.Contains(string(data), `"https://example.com/mcp"`) ||
		!strings.Contains(string(data), `"type": "http"`) {
		t.Fatalf("MCP config = %s, %v", data, err)
	}

	settings["mcp_format"] = "claude" // vendor names are not formats
	if _, err := (command{}).BuildCommand(spec); err == nil || !strings.Contains(err.Error(), "unsupported MCP config format") {
		t.Fatalf("mcp_format claude: err = %v", err)
	}

	delete(settings, "mcp_format") // without a format no file is written and the group drops
	cmd, err = command{}.BuildCommand(spec)
	if err != nil || cmd.ConfigFile != "" || len(cmd.Args) != 0 {
		t.Fatalf("without mcp_format: %+v, %v", cmd, err)
	}
}

func TestCommandEnvPlaceholdersAndSessionRegex(t *testing.T) {
	spec := commandSpec(t, map[string]any{
		"binary":        "mycli",
		"env":           map[string]any{"CUSTOM_FLAG": "yes", "FACTORY_NODE": "ignored"},
		"session_regex": `session=([a-z0-9-]+)`,
		"args":          []any{"--work={work_dir}", "--task={task_id}", "--env={env}", "--branch={branch}"},
		"resume_args":   []any{"--resume={session_id}"},
	})
	spec.TrackSession = true
	spec.Env["FACTORY_TASK_ID"] = "T-42"
	spec.Env["FACTORY_ENV"] = "main"
	spec.Env["FACTORY_BRANCH"] = "feat/t-42"
	cmd, err := command{}.BuildCommand(spec)
	if err != nil {
		t.Fatalf("BuildCommand: %v", err)
	}
	wantArgs := []string{"--work=/tmp/work", "--task=T-42", "--env=main", "--branch=feat/t-42"}
	if !slices.Equal(cmd.Args, wantArgs) {
		t.Fatalf("Args = %v, want %v", cmd.Args, wantArgs)
	}
	if cmd.Env["CUSTOM_FLAG"] != "yes" || cmd.Env["FACTORY_NODE"] != "implement" {
		t.Fatalf("Env = %v", cmd.Env)
	}
	if cmd.SessionFromLine == nil || cmd.SessionFromLine([]byte("session=abc-123\n")) != "abc-123" {
		t.Fatal("SessionFromLine did not extract regex capture")
	}
	spec.ResumeSessionID = "abc-123"
	resumed, err := command{}.BuildCommand(spec)
	if err != nil || !slices.Equal(resumed.Args, []string{"--resume=abc-123"}) {
		t.Fatalf("resumed = %+v, %v", resumed, err)
	}
}
