package factorycmd_test

import (
	"bytes"
	"context"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/factorycmd"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

type acmeAgent struct{}

func (acmeAgent) Name() string { return "acme" }
func (acmeAgent) BuildCommand(runtimekit.AgentRunSpec) (runtimekit.AgentCmd, error) {
	return runtimekit.AgentCmd{Binary: "acme"}, nil
}

type acmePlugin struct{}

func (acmePlugin) Name() string { return "acme-plugin" }
func (acmePlugin) Register(r *core.Registry) error {
	runtimekit.RegisterAgent(r, acmeAgent{})
	core.RegisterProviderDoc(r, core.ProviderDoc{
		Kind: core.DocKindAgent, Name: "acme", ConfigPath: "factory.yaml: agents.<name>",
		Summary: "acme test agent", Doc: "# acme\n",
	})
	return nil
}

func TestRunListsExtraPluginProvider(t *testing.T) {
	var out, errBuf bytes.Buffer
	code := factorycmd.Run(context.Background(), []string{"plugins", "agents"}, strings.NewReader(""), &out, &errBuf, acmePlugin{})
	if code != 0 {
		t.Fatalf("exit %d, stderr: %s", code, errBuf.String())
	}
	for _, want := range []string{"acme", "acme test agent", "command", "claude"} {
		if !strings.Contains(out.String(), want) {
			t.Errorf("want %q in output:\n%s", want, out.String())
		}
	}
}

func TestRunReturnsExitCodeForErrors(t *testing.T) {
	var out, errBuf bytes.Buffer
	if code := factorycmd.Run(context.Background(), []string{"nope"}, strings.NewReader(""), &out, &errBuf); code != 2 {
		t.Fatalf("exit %d, want 2 for an unknown command", code)
	}
	if !strings.Contains(errBuf.String(), `unknown command "nope"`) {
		t.Fatalf("stderr = %q", errBuf.String())
	}
}
