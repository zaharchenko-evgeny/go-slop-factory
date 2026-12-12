package air

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os/exec"
	"strings"
	"time"
)

// service is one Air Blocks backend. Each has its own base path and, on deployed stacks, its own
// OAuth audience, so each may need its own token.
type service struct {
	label    string // for errors
	path     string // base path under the API host
	tokenEnv string // default per-service token variable
	extraKey string // surface extra key naming the per-service token variable
}

var (
	svcEnvConfigs  = service{"air-backend", "/air-backend", "AIR_BACKEND_TOKEN", "backend_token_env"}
	svcAutomations = service{"air-automations-backend", "/air-automations-backend/api/v1", "AIR_AUTOMATIONS_TOKEN", "automations_token_env"}
	svcGateway     = service{"air-automations-gateway", "/air-automations-gateway/api/v1", "AIR_GATEWAY_TOKEN", "gateway_token_env"}
)

const (
	defaultBaseURL  = "https://api.jetbrains.cloud"
	defaultTokenEnv = "AIR_API_TOKEN"
	// defaultTokenCmd mints a short-lived OAuth token per backend audience. It runs only when
	// neither the per-service nor the unified token variable is set.
	defaultTokenCmd = "jcp-mcp-bridge token --env prod --audience {audience}"
	defaultTokenTTL = 10 * time.Minute
	// tokenCmdTimeout bounds the mint so a hung network refresh cannot stall a command.
	tokenCmdTimeout = 30 * time.Second
)

// tokenEntry is a token the token command minted, with the end of its cache lifetime.
type tokenEntry struct {
	value   string
	expires time.Time
}

// client speaks the env-configs, automations-backend and automations-gateway REST contracts.
// Remote objects stay as decoded JSON maps: the surface only reads a few fields and diffs the rest.
type client struct {
	base  string
	hc    *http.Client
	token func(context.Context, service) (string, error)
}

func (s *Surface) newClient() *client {
	base := cmp.Or(s.extra("base_url"), s.getenv("AIR_API_URL"), defaultBaseURL)
	return &client{base: strings.TrimRight(base, "/"), hc: s.client, token: s.token}
}

// token resolves the per-service token (extra.<svc>_token_env or AIR_<SVC>_TOKEN), falls back to
// the unified token (extra.token_env or AIR_API_TOKEN), and only then mints one with extra.token_cmd
// (default jcp-mcp-bridge) for the service audience, caching it for extra.token_ttl.
func (s *Surface) token(ctx context.Context, svc service) (string, error) {
	own := cmp.Or(s.extra(svc.extraKey), svc.tokenEnv)
	unified := cmp.Or(s.extra("token_env"), defaultTokenEnv)
	if t := cmp.Or(s.getenv(own), s.getenv(unified)); t != "" {
		return t, nil
	}
	noToken := fmt.Errorf("surface %q: no token for %s: set %s or %s", s.name, svc.label, own, unified)
	if t, ok := s.cachedToken(svc.label); ok {
		return t, nil
	}
	cmd := cmp.Or(s.extra("token_cmd"), defaultTokenCmd)
	argv := strings.Fields(strings.ReplaceAll(cmd, "{audience}", svc.label))
	if cmd == "none" || len(argv) == 0 {
		return "", noToken
	}
	ctx, cancel := context.WithTimeout(ctx, tokenCmdTimeout)
	defer cancel()
	out, err := exec.CommandContext(ctx, argv[0], argv[1:]...).Output()
	if err == nil {
		if t := strings.TrimSpace(string(out)); t != "" {
			s.storeToken(svc.label, t, s.tokenTTL)
			return t, nil
		}
		err = errors.New("empty output")
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if hint := lastLine(exit.Stderr); hint != "" {
			err = fmt.Errorf("%w: %s", err, hint)
		}
	}
	return "", fmt.Errorf("%w (token command %q: %v)", noToken, argv[0], err)
}

// lastLine is the last non-empty line of a command's stderr, where the bridge prints its hint.
func lastLine(b []byte) string {
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" {
			return l
		}
	}
	return ""
}

// cachedToken returns a token the token command minted inside extra.token_ttl.
func (s *Surface) cachedToken(label string) (string, bool) {
	s.tokenMu.Lock()
	defer s.tokenMu.Unlock()
	e, ok := s.tokens[label]
	if !ok || !time.Now().Before(e.expires) {
		return "", false
	}
	return e.value, true
}

func (s *Surface) storeToken(label, value string, ttl time.Duration) {
	if ttl <= 0 {
		return
	}
	s.tokenMu.Lock()
	defer s.tokenMu.Unlock()
	s.tokens[label] = tokenEntry{value: value, expires: time.Now().Add(ttl)}
}

// parseTokenTTL reads extra.token_ttl: a duration string such as "10m", or 0 to mint on every call.
func parseTokenTTL(v any) (time.Duration, error) {
	if v == nil {
		return defaultTokenTTL, nil
	}
	if n, ok := v.(int); ok && n == 0 {
		return 0, nil
	}
	s, ok := v.(string)
	if !ok {
		return 0, fmt.Errorf("want a duration string such as \"10m\" or 0 to mint on every call, got %T", v)
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, err
	}
	if d < 0 {
		return 0, errors.New("must not be negative")
	}
	return d, nil
}

type object = map[string]any

func (c *client) do(ctx context.Context, svc service, method, path string, in, out any) error {
	tok, err := c.token(ctx, svc)
	if err != nil {
		return err
	}
	u := c.base + svc.path + path
	var body io.Reader
	if in != nil {
		b, err := json.Marshal(in)
		if err != nil {
			return err
		}
		body = bytes.NewReader(b)
	}
	req, err := http.NewRequestWithContext(ctx, method, u, body)
	if err != nil {
		return err
	}
	req.Header.Set("Authorization", "Bearer "+tok)
	req.Header.Set("Accept", "application/json")
	if in != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	resp, err := c.hc.Do(req)
	if err != nil {
		return fmt.Errorf("air %s %s: %w", method, u, err)
	}
	defer resp.Body.Close()
	data, _ := io.ReadAll(io.LimitReader(resp.Body, 4<<20))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("air %s %s: %s: %s", method, u, resp.Status, strings.TrimSpace(string(data)))
	}
	if out != nil && len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return fmt.Errorf("air %s %s: decode response: %w", method, u, err)
		}
	}
	return nil
}

// list decodes a bare array (env-configs) or the first array found under one of keys (automations, bots).
// Envelope lists are read page by page: Air defaults to 40 items and reports nextCursor/hasMore.
func (c *client) list(ctx context.Context, svc service, path string, keys ...string) ([]object, error) {
	var items []object
	cursor := ""
	for {
		p := path + "?limit=100"
		if strings.Contains(path, "?") {
			p = path + "&limit=100"
		}
		if cursor != "" {
			p += "&cursor=" + url.QueryEscape(cursor)
		}
		var raw json.RawMessage
		if err := c.do(ctx, svc, http.MethodGet, p, nil, &raw); err != nil {
			return nil, err
		}
		var page []object
		if json.Unmarshal(raw, &page) == nil {
			return append(items, page...), nil
		}
		var env map[string]json.RawMessage
		if err := json.Unmarshal(raw, &env); err != nil {
			return nil, fmt.Errorf("air GET %s: unexpected list body", path)
		}
		found := false
		for _, k := range keys {
			if v, ok := env[k]; ok {
				if err := json.Unmarshal(v, &page); err != nil {
					return nil, fmt.Errorf("air GET %s: %q is not a list", path, k)
				}
				found = true
				break
			}
		}
		if !found {
			return items, nil
		}
		items = append(items, page...)
		var hasMore bool
		_ = json.Unmarshal(env["hasMore"], &hasMore)
		var next string
		_ = json.Unmarshal(env["nextCursor"], &next)
		if !hasMore || next == "" || next == cursor {
			return items, nil
		}
		cursor = next
	}
}

func seg(id string) string { return "/" + url.PathEscape(id) }

// ---- env-configs (/air-backend) ----

func (c *client) listEnvConfigs(ctx context.Context, projectID string) ([]object, error) {
	p := "/env-configs"
	if projectID != "" {
		p += "?orgProjectId=" + url.QueryEscape(projectID)
	}
	return c.list(ctx, svcEnvConfigs, p, "envConfigs", "items", "content")
}

func (c *client) createEnvConfig(ctx context.Context, body object) (object, error) {
	var out object
	return out, c.do(ctx, svcEnvConfigs, http.MethodPost, "/env-configs", body, &out)
}

func (c *client) updateEnvConfig(ctx context.Context, id string, body object) error {
	return c.do(ctx, svcEnvConfigs, http.MethodPatch, "/env-configs"+seg(id), body, nil)
}

func (c *client) deleteEnvConfig(ctx context.Context, id string) error {
	return c.do(ctx, svcEnvConfigs, http.MethodDelete, "/env-configs"+seg(id), nil, nil)
}

// ---- automations-backend ----

func (c *client) listAutomations(ctx context.Context, projectID string) ([]object, error) {
	p := "/automations/personal"
	if projectID != "" {
		p = "/automations/project" + seg(projectID)
	}
	return c.list(ctx, svcAutomations, p, "automations", "items", "content")
}

// saveAutomation creates (id null) or updates (id set) an automation; either way Air stores a new snapshot.
func (c *client) saveAutomation(ctx context.Context, body object) (object, error) {
	var out object
	return out, c.do(ctx, svcAutomations, http.MethodPost, "/automations", body, &out)
}

func (c *client) setPaused(ctx context.Context, id string, paused bool) error {
	return c.do(ctx, svcAutomations, http.MethodPatch, "/automations"+seg(id), object{"paused": paused}, nil)
}

func (c *client) deleteAutomation(ctx context.Context, id string) error {
	return c.do(ctx, svcAutomations, http.MethodDelete, "/automations"+seg(id), nil, nil)
}

func (c *client) putNotification(ctx context.Context, snapshotID string, body object) error {
	return c.do(ctx, svcAutomations, http.MethodPut, "/notifications"+seg(snapshotID), body, nil)
}

func (c *client) stopRun(ctx context.Context, runID string) error {
	return c.do(ctx, svcAutomations, http.MethodPost, "/automations/runs"+seg(runID)+"/stop", nil, nil)
}

func (c *client) listBots(ctx context.Context, projectID string) ([]object, error) {
	return c.list(ctx, svcAutomations, "/bots/project"+seg(projectID), "bots", "items", "content")
}

func (c *client) createBot(ctx context.Context, body object) error {
	return c.do(ctx, svcAutomations, http.MethodPost, "/bots", body, nil)
}

func (c *client) updateBot(ctx context.Context, id string, body object) error {
	return c.do(ctx, svcAutomations, http.MethodPut, "/bots"+seg(id), body, nil)
}

func (c *client) deleteBot(ctx context.Context, id string) error {
	return c.do(ctx, svcAutomations, http.MethodDelete, "/bots"+seg(id), nil, nil)
}

// ---- automations-gateway ----

// runNow is the manual "Run Now": Air answers 202 {runId, statusUrl}.
func (c *client) runNow(ctx context.Context, automationID string, body object) (object, error) {
	var out object
	return out, c.do(ctx, svcGateway, http.MethodPost, "/automations"+seg(automationID), body, &out)
}

// ---- field access on remote objects ----

func str(o object, keys ...string) string {
	for _, k := range keys {
		if v, ok := o[k].(string); ok && v != "" {
			return v
		}
	}
	return ""
}

func automationID(o object) string { return str(o, "automationId", "id") }

// snapshotID reads automationSnapshotId from AutomationResponse (with fallbacks for older shapes).
func snapshotID(o object) string {
	return str(o, "automationSnapshotId", "latestSnapshotId", "snapshotId")
}

func botID(o object) string { return str(o, "botId", "id") }
