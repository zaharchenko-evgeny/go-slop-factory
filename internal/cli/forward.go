package cli

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/internal/ui"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// forwardCommand forwards a command and turns its exit code into an error.
func (a *App) forwardCommand(ctx context.Context, c invocation, name string) (bool, error) {
	exit, forwarded, err := a.forward(ctx, c, name)
	if err == nil && forwarded && exit != 0 {
		err = &ExitError{Code: exit}
	}
	return forwarded, err
}

// forward runs a state command through the surface's RemoteSurface, when it has one. It reports false
// when the command must run in this process: the surface is not remote, forwards nothing from here, or
// the definition or surface cannot be resolved (the command then reports that error itself).
func (a *App) forward(ctx context.Context, c invocation, name string) (exit int, forwarded bool, err error) {
	def, err := plugins.LoadDefinition(a.Reg, c.dir)
	if err != nil {
		return 0, false, nil
	}
	surf, _, err := a.resolveSurface(def, c.surface)
	if err != nil {
		return 0, false, nil
	}
	remote, ok := surf.(runtimekit.RemoteSurface)
	if !ok {
		return 0, false, nil
	}
	args, stdin, err := a.expandFileArgs(c.dir, name, c.args)
	if err != nil {
		return 0, false, &ExitError{Code: 2, Err: err}
	}
	if stdin == nil {
		stdin = a.Stdin
	}
	// The surface names itself in the forwarded command line.
	var global []string
	if c.json {
		global = append(global, "--json")
	}
	req := runtimekit.ForwardRequest{
		Args:   append(append(global, name), args...),
		Stdin:  stdin,
		Stdout: a.Stdout,
		Stderr: a.Stderr,
		TTY:    isInteractiveTTY(a.Stdin, a.Stdout),
	}
	return remote.Forward(ctx, def, req)
}

// remoteSnapshot reads one factory's status and tasks from a surface whose state lives elsewhere: the
// surface's own status, and `task list` run next to the journal. A stopped factory has no tasks to
// read. It reports handled false inside the surface's own pod, where the caller reads the state directly.
func remoteSnapshot(ctx context.Context, def core.Definition, surf core.Surface, remote runtimekit.RemoteSurface) (st core.SurfaceStatus, tasks ui.TasksInfo, handled bool, err error) {
	if st, err = surf.Status(ctx, def); err != nil || !st.Running {
		return st, tasks, true, err
	}
	handled, err = forwardJSON(ctx, def, remote, &tasks, "task", "list")
	return st, tasks, handled, err
}

// forwardJSON runs a command next to the state and decodes its JSON into v. It reports false inside the
// surface's own pod.
func forwardJSON(ctx context.Context, def core.Definition, remote runtimekit.RemoteSurface, v any, args ...string) (bool, error) {
	var out, errOut bytes.Buffer
	exit, forwarded, err := remote.Forward(ctx, def, runtimekit.ForwardRequest{
		Args: append([]string{"--json"}, args...), Stdout: &out, Stderr: &errOut,
	})
	name := strings.Join(args[:min(2, len(args))], " ")
	switch {
	case err != nil:
		return true, err
	case !forwarded:
		return false, nil
	case exit != 0:
		return true, fmt.Errorf("%s exited %d: %s", name, exit, strings.TrimSpace(errOut.String()))
	}
	if err := json.Unmarshal(out.Bytes(), v); err != nil {
		return true, fmt.Errorf("parse %s: %w", name, err)
	}
	return true, nil
}

// flagKind is how a forwarded flag's laptop file argument becomes literal input.
type flagKind int

const (
	kindText     flagKind = iota // @path is replaced by the file's text
	kindBatch                    // a path is replaced by "-" and the file goes to stdin
	kindJSONFile                 // --x-file path becomes --x with the JSON text
	kindJSON                     // @path or a bare path becomes the JSON text
	kindField                    // key=@path becomes key=text
)

// expandFileArgs replaces the laptop files named in args with their content, because the remote side
// cannot read them. It returns the new args and the stdin to forward (nil means the caller's stdin).
func (a *App) expandFileArgs(dir, name string, args []string) ([]string, io.Reader, error) {
	key := name
	if name == "task" && len(args) > 0 {
		key = "task " + args[0]
	}
	lookup, anyAt := a.forwardFlagLookup(dir, key, args)
	if lookup == nil {
		return args, nil, nil
	}

	var stdin io.Reader
	out := make([]string, 0, len(args))
	for i := 0; i < len(args); i++ {
		arg := args[i]
		if arg == "--" {
			out = append(out, args[i:]...)
			break
		}
		if !strings.HasPrefix(arg, "-") || len(arg) < 2 {
			out = append(out, arg)
			continue
		}
		prefix := "--"
		if !strings.HasPrefix(arg, "--") {
			prefix = "-"
		}
		flagName, val, eq := strings.Cut(strings.TrimPrefix(arg, prefix), "=")
		kind, newName, known := lookup(flagName)
		if !known && !anyAt {
			out = append(out, arg)
			continue
		}
		if !known {
			kind, newName = kindText, flagName
		}
		if !eq {
			// A known flag takes the next argument; an unknown payload flag only when it is an @file.
			if i+1 >= len(args) || (!known && !strings.HasPrefix(args[i+1], "@")) {
				out = append(out, arg)
				continue
			}
			i++
			val = args[i]
		}
		if kind == kindBatch {
			if val != "-" {
				b, err := os.ReadFile(val)
				if err != nil {
					return nil, nil, fmt.Errorf("read --%s: %w", flagName, err)
				}
				stdin = bytes.NewReader(b)
				val = "-"
			}
		} else {
			var err error
			if val, err = expandValue(kind, flagName, val); err != nil {
				return nil, nil, err
			}
		}
		if eq {
			out = append(out, prefix+newName+"="+val)
		} else {
			out = append(out, prefix+newName, val)
		}
	}
	return out, stdin, nil
}

// expandValue reads the file a flag value names and returns the literal value the remote side expects.
func expandValue(kind flagKind, flagName, val string) (string, error) {
	switch kind {
	case kindField:
		k, v, ok := strings.Cut(val, "=")
		if _, isFile := textFile(v); !ok || !isFile {
			return val, nil
		}
		text, err := readForwardText(flagName, v)
		return k + "=" + text, err
	case kindJSONFile:
		return readForwardJSON(flagName, val)
	case kindJSON:
		if path, ok := jsonFile(val); ok {
			return readForwardJSON(flagName, path)
		}
		return val, nil
	default:
		if _, ok := textFile(val); !ok {
			return val, nil
		}
		return readForwardText(flagName, val)
	}
}

func readForwardText(flagName, val string) (string, error) {
	b, err := os.ReadFile(strings.TrimPrefix(val, "@"))
	if err != nil {
		return "", fmt.Errorf("read --%s %s: %w", flagName, val, err)
	}
	// The remote side would read a text that starts with @ as another file name.
	if _, ok := textFile(string(b)); ok {
		return "", fmt.Errorf("cannot forward --%s %s: the file text starts with @", flagName, val)
	}
	return string(b), nil
}

func readForwardJSON(flagName, path string) (string, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", fmt.Errorf("read --%s %s: %w", flagName, path, err)
	}
	var buf bytes.Buffer
	if err := json.Compact(&buf, b); err != nil {
		return "", fmt.Errorf("parse --%s %s: %w", flagName, path, err)
	}
	return buf.String(), nil
}

// reportJSONFlags names the JSON-typed payload flags of the node that `outcome` or `do` targets.
func (a *App) reportJSONFlags(dir, command string, args []string) map[string]bool {
	hint := peekFlag(args, "node")
	if hint == "" {
		hint = os.Getenv("FACTORY_NODE")
	}
	cw, _ := a.tryCompileWorkflow(dir)
	flags := map[string]bool{}
	inputs := core.DescribeInputs(cw, hint)
	if command == "do" {
		inputs = core.DescribeActionInputs(cw, hint)
	}
	for _, in := range inputs {
		if in.Type == core.ArgJSON {
			flags[strings.ReplaceAll(in.Field, "_", "-")] = true
		}
	}
	return flags
}

type flagLookup func(flag string) (kind flagKind, newName string, ok bool)

// forwardFlagLookup says which flags of the command key carry laptop files. anyAt is set when an
// unknown flag with an @file value must be expanded too (the payload flags of a report depend on the node).
func (a *App) forwardFlagLookup(dir, key string, args []string) (lookup flagLookup, anyAt bool) {
	switch key {
	case "task submit":
		return func(f string) (flagKind, string, bool) {
			switch f {
			case "body":
				return kindText, f, true
			case "batch":
				return kindBatch, f, true
			}
			return 0, "", false
		}, false
	case "task followup":
		return func(f string) (flagKind, string, bool) { return kindText, f, f == "prompt" }, false
	case "outcome", "do":
		jsonFlags := a.reportJSONFlags(dir, key, args)
		return func(f string) (flagKind, string, bool) {
			switch {
			case f == "note":
				return kindText, f, true
			case f == "field":
				return kindField, f, true
			case jsonFlags[f]:
				return kindJSON, f, true
			case strings.HasSuffix(f, "-file") && jsonFlags[strings.TrimSuffix(f, "-file")]:
				return kindJSONFile, strings.TrimSuffix(f, "-file"), true
			}
			return 0, "", false
		}, true
	}
	return nil, false
}
