package cli

import (
	"context"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io"
	"net/http"
	"os"
	"sort"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/triggerkit"
)

// cmdTrigger fires a webhook declared in factory.yaml: over HTTP when a URL is given, else through the local engine.
func (a *App) cmdTrigger(ctx context.Context, dir, surfaceOverride string, args []string, jsonOut bool) error {
	fs := flag.NewFlagSet("trigger", flag.ContinueOnError)
	fs.SetOutput(a.Stderr)
	baseURL := fs.String("url", os.Getenv("FACTORY_WEBHOOK_URL"), "webhook receiver base URL (default $FACTORY_WEBHOOK_URL)")
	local := fs.Bool("local", false, "process through the local engine even when $FACTORY_WEBHOOK_URL is set")
	payload := fs.String("payload", "{}", "JSON payload")
	tokenEnv := fs.String("token-env", "", "env var holding the API key (default: the webhook's api_key_env)")
	envName := fs.String("env", "", "environment name (local mode)")
	dryRun := fs.Bool("dry-run", false, "decide without applying effects (local mode)")
	if err := parseFlagsFlexible(fs, args); err != nil {
		return &ExitError{Code: 2, Err: err}
	}
	if fs.NArg() < 1 {
		return &ExitError{Code: 2, Err: errors.New("usage: factory trigger <webhook> [--payload JSON] [--url U] [--local] [--token-env V] [--env E] [--dry-run]")}
	}
	name := fs.Arg(0)
	def, err := plugins.LoadDefinition(a.Reg, dir)
	if err != nil {
		return err
	}
	hooks, err := triggerkit.Webhooks(def)
	if err != nil {
		return err
	}
	wh, ok := hooks[name]
	if !ok {
		return unknownWebhook(hooks, name)
	}
	var body any
	if err := json.Unmarshal([]byte(*payload), &body); err != nil {
		return &ExitError{Code: 2, Err: fmt.Errorf("--payload is not valid JSON: %w", err)}
	}
	if *local {
		*baseURL = ""
	}
	// Non-executor (remote) surfaces have no local daemon loop to receive the event.
	if surf, surfName, err := a.resolveSurface(def, surfaceOverride); err == nil {
		if _, isExec := surf.(runtimekit.ExecutorSurface); !isExec && *baseURL == "" && !*local {
			return &ExitError{Code: 2, Err: fmt.Errorf("surface %q requires --url (or pass --local to evaluate against the local engine)", surfName)}
		}
	}
	if *baseURL != "" {
		keyEnv := *tokenEnv
		if keyEnv == "" {
			keyEnv = wh.APIKeyEnv
		}
		path := wh.Path
		if path == "" {
			path = "/events/" + name
		}
		return a.postWebhook(ctx, strings.TrimRight(*baseURL, "/")+path, keyEnv, *payload, name, jsonOut)
	}

	ev := triggerkit.ParseWebhookEvent(name, body, "", time.Now().UTC())
	if *envName != "" {
		ev.Environment = *envName
	}
	tick, queued, err := a.runWebhookLocal(ctx, def, surfaceOverride, name, *payload, &ev, *dryRun)
	if err != nil {
		return err
	}
	return a.printTrigger(name, ev, tick, queued, jsonOut)
}

// unknownWebhook names the webhook that factory.yaml does not declare and lists the configured ones.
func unknownWebhook(hooks map[string]triggerkit.WebhookConfig, name string) error {
	names := make([]string, 0, len(hooks))
	for k := range hooks {
		names = append(names, k)
	}
	sort.Strings(names)
	return &ExitError{Code: 2, Err: fmt.Errorf("unknown webhook %q (configured: %s)", name, strings.Join(names, ", "))}
}

// runWebhookLocal evaluates the event in a dry run, or submits it to the surface. It reports the tick and whether it was queued.
func (a *App) runWebhookLocal(ctx context.Context, def core.Definition, surfaceOverride, name, payload string, ev *core.Event, dryRun bool) (*core.TickResult, bool, error) {
	if dryRun {
		cw, err := core.Compile(def, a.Reg)
		if err != nil {
			return nil, false, err
		}
		eng, err := core.NewEngine(cw, a.Reg, core.EngineOptions{})
		if err != nil {
			return nil, false, err
		}
		defer eng.Close()
		envResolved, ref, err := bindTask(ctx, eng, ev.Environment, ev.Task)
		if err != nil {
			return nil, false, err
		}
		if ev.Task.ID != "" {
			ev.Task = ref
		}
		ev.Environment = envResolved
		ev.Key = core.EffectKey("webhook", envResolved, name, payload)
		pr, err := eng.ProcessEvent(ctx, *ev, nil, core.ProcessOpts{DryRun: true})
		if err != nil {
			return nil, false, err
		}
		return pr.Tick, false, nil
	}
	ev.Key = uniqueKey("webhook", ev.Environment, name, payload)
	surf, _, err := a.resolveSurface(def, surfaceOverride)
	if err != nil {
		return nil, false, err
	}
	res, err := surf.Submit(ctx, def, core.Delivery{Event: *ev})
	if err != nil {
		return nil, false, err
	}
	return res.Tick, res.Queued, nil
}

// printTrigger writes the result of a local trigger, as JSON or as a line of text.
func (a *App) printTrigger(name string, ev core.Event, tick *core.TickResult, queued, jsonOut bool) error {
	if jsonOut {
		out := map[string]any{"mode": "local", "webhook": name, "tick": tick}
		if queued {
			out["queued"] = true
		}
		return writeJSON(a.Stdout, out)
	}
	if queued {
		fmt.Fprintf(a.Stdout, "queued %s: %s\n", ev.Key, queuedNote)
	} else if tick != nil {
		printTickResult(a.Stdout, tick)
	}
	return nil
}

// postWebhook sends payload to url with the API key from keyEnv and prints the receiver's reply.
func (a *App) postWebhook(ctx context.Context, url, keyEnv, payload, name string, jsonOut bool) error {
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, url, strings.NewReader(payload))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if keyEnv != "" {
		token := os.Getenv(keyEnv)
		if token == "" {
			return fmt.Errorf("webhook API key env %s is empty", keyEnv)
		}
		req.Header.Set("Authorization", "ApiKey "+token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	raw, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return err
	}
	if resp.StatusCode/100 != 2 {
		return fmt.Errorf("POST %s: %s: %s", url, resp.Status, strings.TrimSpace(string(raw)))
	}
	text := strings.TrimSpace(string(raw))
	if !jsonOut {
		_, err = fmt.Fprintln(a.Stdout, text)
		return err
	}
	var response any = text
	if json.Valid(raw) {
		response = json.RawMessage(raw)
	}
	return writeJSON(a.Stdout, map[string]any{"mode": "remote", "webhook": name, "status": resp.StatusCode, "response": response})
}
