package cli_test

import (
	"bytes"
	"context"
	"io"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/cli"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
)

type forwarded struct {
	Args  []string
	Stdin string
}

// remoteSurface records the requests it is asked to forward.
type remoteSurface struct {
	core.Surface
	mu       sync.Mutex
	calls    []forwarded
	exit     int
	forwards bool
}

func (*remoteSurface) Name() string { return "remote" }
func (*remoteSurface) Status(context.Context, core.Definition) (core.SurfaceStatus, error) {
	return core.SurfaceStatus{Surface: "remote"}, nil
}

func (r *remoteSurface) Forward(_ context.Context, _ core.Definition, req core.ForwardRequest) (int, bool, error) {
	in, _ := io.ReadAll(req.Stdin)
	r.mu.Lock()
	defer r.mu.Unlock()
	r.calls = append(r.calls, forwarded{Args: req.Args, Stdin: string(in)})
	return r.exit, r.forwards, nil
}

type remotePlugin struct{ surf *remoteSurface }

func (remotePlugin) Name() string { return "remote" }
func (p remotePlugin) Register(r *core.Registry) error {
	r.RegisterSurface("remote", func(string, core.SurfaceConfig, *core.Registry) (core.Surface, error) { return p.surf, nil })
	return nil
}

func runRemote(t *testing.T, surf *remoteSurface, args ...string) (string, error) {
	t.Helper()
	var out, errBuf bytes.Buffer
	app, err := cli.NewApp(strings.NewReader("laptop stdin"), &out, &errBuf, remotePlugin{surf})
	if err != nil {
		t.Fatal(err)
	}
	err = app.Run(context.Background(), args)
	return out.String() + errBuf.String(), err
}

func writeTemp(t *testing.T, name, content string) string {
	t.Helper()
	p := filepath.Join(t.TempDir(), name)
	if err := os.WriteFile(p, []byte(content), 0o644); err != nil {
		t.Fatal(err)
	}
	return p
}

func TestStateCommandsAreForwardedToARemoteSurface(t *testing.T) {
	dir := validateDef(t, "http://127.0.0.1:1", closerNode)
	body := writeTemp(t, "body.md", "multi\nline body")
	batch := writeTemp(t, "batch.json", `[{"title":"a"}]`)
	for _, tc := range []struct {
		name      string
		args      []string
		wantArgs  []string
		wantStdin string
	}{
		{"body file", []string{"--json", "task", "submit", "--title", "t", "--body", "@" + body},
			[]string{"--surface", "remote", "--json", "task", "submit", "--title", "t", "--body", "multi\nline body"}, "laptop stdin"},
		{"body file with =", []string{"task", "submit", "--title=t", "--body=@" + body},
			[]string{"--surface", "remote", "task", "submit", "--title=t", "--body=multi\nline body"}, "laptop stdin"},
		{"literal body", []string{"task", "submit", "--title", "t", "--body", "plain"},
			[]string{"--surface", "remote", "task", "submit", "--title", "t", "--body", "plain"}, "laptop stdin"},
		{"batch", []string{"task", "submit", "--batch", batch},
			[]string{"--surface", "remote", "task", "submit", "--batch", "-"}, `[{"title":"a"}]`},
		{"batch from stdin", []string{"task", "submit", "--batch", "-"},
			[]string{"--surface", "remote", "task", "submit", "--batch", "-"}, "laptop stdin"},
		{"reply", []string{"task", "reply", "T-1", "go ahead"},
			[]string{"--surface", "remote", "task", "reply", "T-1", "go ahead"}, "laptop stdin"},
		{"followup prompt file", []string{"task", "followup", "T-1", "--prompt", "@" + body},
			[]string{"--surface", "remote", "task", "followup", "T-1", "--prompt", "multi\nline body"}, "laptop stdin"},
		{"tick", []string{"tick", "--all"}, []string{"--surface", "remote", "tick", "--all"}, "laptop stdin"},
		{"reconcile", []string{"reconcile"}, []string{"--surface", "remote", "reconcile"}, "laptop stdin"},
		{"logs", []string{"logs", "--run", "X"}, []string{"--surface", "remote", "logs", "--run", "X"}, "laptop stdin"},
		{"trigger without url", []string{"trigger", "hook", "--payload", "{}"},
			[]string{"--surface", "remote", "trigger", "hook", "--payload", "{}"}, "laptop stdin"},
		{"outcome apply", []string{"outcome", "done", "--apply", "--task", "T-1", "--node", "closer", "--note", "@" + body},
			[]string{"--surface", "remote", "outcome", "done", "--apply", "--task", "T-1", "--node", "closer", "--note", "multi\nline body"}, "laptop stdin"},
		{"outcome apply keeps a flag value that is not a file", []string{"outcome", "--apply", "--note", "@" + body, "done"},
			[]string{"--surface", "remote", "outcome", "--apply", "--note", "multi\nline body", "done"}, "laptop stdin"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			surf := &remoteSurface{forwards: true}
			// -C is the laptop's definition directory; the remote side has its own.
			args := append([]string{"-C", dir, "--surface", "remote"}, tc.args...)
			if out, err := runRemote(t, surf, args...); err != nil {
				t.Fatalf("run: %v\n%s", err, out)
			}
			if len(surf.calls) != 1 {
				t.Fatalf("forwarded %d times, want 1", len(surf.calls))
			}
			got := surf.calls[0]
			if !slices.Equal(got.Args, tc.wantArgs) || got.Stdin != tc.wantStdin {
				t.Fatalf("forwarded %q stdin %q\nwant      %q stdin %q", got.Args, got.Stdin, tc.wantArgs, tc.wantStdin)
			}
		})
	}
}

func TestForwardedExitCodeBecomesTheExitCode(t *testing.T) {
	dir := validateDef(t, "http://127.0.0.1:1", closerNode)
	surf := &remoteSurface{forwards: true, exit: 7}
	_, err := runRemote(t, surf, "-C", dir, "--surface", "remote", "tick", "--all")
	if exitCode(err) != 7 {
		t.Fatalf("err = %v, want exit 7", err)
	}
}

func TestMissingFileFailsBeforeForwarding(t *testing.T) {
	dir := validateDef(t, "http://127.0.0.1:1", closerNode)
	surf := &remoteSurface{forwards: true}
	_, err := runRemote(t, surf, "-C", dir, "--surface", "remote", "task", "submit", "--title", "t", "--body", "@/no/such/file")
	if exitCode(err) != 2 || len(surf.calls) != 0 {
		t.Fatalf("err = %v, calls = %d, want exit 2 and no forward", err, len(surf.calls))
	}
}

func TestLaptopAndAgentCommandsAreNeverForwarded(t *testing.T) {
	dir := validateDef(t, "http://127.0.0.1:1", closerNode)
	for _, args := range [][]string{
		{"describe"}, {"status"}, {"validate"}, {"plugins"}, {"help"},
		{"task", "open", "T-1"},
		{"trigger", "hook", "--url", "http://127.0.0.1:1"},
		{"outcome", "done"},
		{"begin", "--node", "closer"},
	} {
		surf := &remoteSurface{forwards: true}
		_, _ = runRemote(t, surf, append([]string{"-C", dir, "--surface", "remote"}, args...)...)
		if len(surf.calls) != 0 {
			t.Errorf("%v was forwarded: %q", args, surf.calls[0].Args)
		}
	}
}

func TestStateCommandRunsHereWhenTheSurfaceDoesNotForward(t *testing.T) {
	dir := validateDef(t, "http://127.0.0.1:1", closerNode)
	surf := &remoteSurface{forwards: false}
	out, err := runRemote(t, surf, "-C", dir, "--surface", "remote", "logs", "--daemon")
	if len(surf.calls) != 1 {
		t.Fatalf("Forward called %d times, want 1", len(surf.calls))
	}
	if err == nil || !strings.Contains(err.Error(), "no daemon log") {
		t.Fatalf("want the local logs error, got %v\n%s", err, out)
	}
}

func TestSurfaceWithoutRemoteNeverForwards(t *testing.T) {
	dir := validateDef(t, "http://127.0.0.1:1", closerNode)
	_, _, err := runCLI(t, "-C", dir, "--surface", "local", "logs", "--daemon")
	if err == nil || !strings.Contains(err.Error(), "no daemon log") {
		t.Fatalf("want the local logs error, got %v", err)
	}
}

func TestLogsPrintsRunAndDaemonLogs(t *testing.T) {
	dir := validateDef(t, "http://127.0.0.1:1", closerNode)
	sd, err := statekit.NewStateDir("validate-test")
	if err != nil {
		t.Fatal(err)
	}
	for path, text := range map[string]string{
		filepath.Join(sd.LogsDir(), "daemon.log"):          "daemon up\n",
		filepath.Join(sd.LogsDir(), "run-1", "output.log"): "agent says hi\n",
	} {
		if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
			t.Fatal(err)
		}
		if err := os.WriteFile(path, []byte(text), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"logs", "--daemon"}, "daemon up\n"},
		{[]string{"logs", "--run", "run-1"}, "agent says hi\n"},
	} {
		out, _, err := runCLI(t, append([]string{"-C", dir}, tc.args...)...)
		if err != nil || out != tc.want {
			t.Errorf("%v: out %q err %v, want %q", tc.args, out, err, tc.want)
		}
	}
	for _, args := range [][]string{
		{"logs"},
		{"logs", "--daemon", "--run", "run-1"},
		{"logs", "--run", "../x"},
	} {
		if _, _, err := runCLI(t, append([]string{"-C", dir}, args...)...); exitCode(err) != 2 {
			t.Errorf("%v: err = %v, want a usage error", args, err)
		}
	}
	if _, _, err := runCLI(t, "-C", dir, "logs", "--run", "missing"); err == nil || !strings.Contains(err.Error(), "no log of run missing") {
		t.Errorf("missing run: err = %v", err)
	}
}

func TestLogsFollowStreamsAppendedOutput(t *testing.T) {
	dir := validateDef(t, "http://127.0.0.1:1", closerNode)
	sd, err := statekit.NewStateDir("validate-test")
	if err != nil {
		t.Fatal(err)
	}
	path := filepath.Join(sd.LogsDir(), "daemon.log")
	if err := os.MkdirAll(filepath.Dir(path), 0o755); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte("one\n"), 0o644); err != nil {
		t.Fatal(err)
	}
	pr, pw := io.Pipe()
	app, err := cli.NewApp(strings.NewReader(""), pw, io.Discard)
	if err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error, 1)
	go func() {
		done <- app.Run(ctx, []string{"-C", dir, "logs", "--daemon", "--follow"})
		pw.Close()
	}()
	buf := make([]byte, 64)
	read := func(want string) {
		t.Helper()
		var got string
		for !strings.Contains(got, want) {
			n, err := pr.Read(buf)
			if err != nil {
				t.Fatalf("read: %v, got %q want %q", err, got, want)
			}
			got += string(buf[:n])
		}
	}
	read("one\n")
	f, err := os.OpenFile(path, os.O_APPEND|os.O_WRONLY, 0o644)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.WriteString("two\n"); err != nil {
		t.Fatal(err)
	}
	f.Close()
	read("two\n")
	cancel()
	if err := <-done; err != nil {
		t.Fatalf("follow ended with %v", err)
	}
}
