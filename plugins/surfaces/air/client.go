package air

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"slices"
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

const defaultBaseURL = "https://api.jetbrains.cloud"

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

type object = map[string]any

type httpError struct {
	method, url, status, body string
	code                      int
}

func (e *httpError) Error() string {
	return fmt.Sprintf("air %s %s: %s: %s", e.method, e.url, e.status, e.body)
}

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
		return &httpError{method: method, url: u, status: resp.Status, code: resp.StatusCode, body: strings.TrimSpace(string(data))}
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

func (c *client) getEnvConfig(ctx context.Context, id string) (object, error) {
	var out object
	return out, c.do(ctx, svcEnvConfigs, http.MethodGet, "/env-configs"+seg(id), nil, &out)
}

// hydrateEnvConfigs fetches each managed env-config when Air's list endpoint omits variables.
func (c *client) hydrateEnvConfigs(ctx context.Context, envs map[string]object) error {
	for name, it := range envs {
		if _, hasVars := it["variables"]; hasVars {
			continue
		}
		if id := str(it, "id"); id != "" {
			full, err := c.getEnvConfig(ctx, id)
			if err != nil {
				return err
			}
			envs[name] = full
		}
	}
	return nil
}

func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}

// pauseCreated retries transient 403s Air can return right after POST /automations before project
// membership propagates to PATCH /automations/{id}.
func (s *Surface) pauseCreated(ctx context.Context, c *client, id string) error {
	delay := 500 * time.Millisecond
	var err error
	for attempt := range 5 {
		if err = c.setPaused(ctx, id, true); err == nil {
			return nil
		}
		var he *httpError
		if !errors.As(err, &he) || he.code != http.StatusForbidden || attempt == 4 {
			return err
		}
		if s.sleep != nil {
			if serr := s.sleep(ctx, delay); serr != nil {
				return serr
			}
		}
		delay *= 2
	}
	return err
}

func (c *client) createEnvConfig(ctx context.Context, body object) (object, error) {
	var out object
	return out, c.do(ctx, svcEnvConfigs, http.MethodPost, "/env-configs", body, &out)
}

// applyEnvConfigs converges Air env-configs, recreating one when repositoryUrl changes (create-only in Air).
func (c *client) applyEnvConfigs(ctx context.Context, want, cur map[string]object) (map[string]string, error) {
	envIDs := map[string]string{}
	for _, n := range slices.Sorted(maps.Keys(want)) {
		w := want[n]
		if h, ok := cur[n]; ok {
			id := str(h, "id")
			if envSameRepo(w, h) {
				envIDs[n] = id
				if !subset(envComparable(w, h), h) {
					if err := c.updateEnvConfig(ctx, id, w, h); err != nil {
						return nil, err
					}
				}
				continue
			}
			if err := c.deleteEnvConfig(ctx, id); err != nil {
				return nil, err
			}
		}
		out, err := c.createEnvConfig(ctx, w)
		if err != nil {
			return nil, err
		}
		if envIDs[n] = str(out, "id"); envIDs[n] == "" {
			return nil, fmt.Errorf("air: env-config %q created without an id", n)
		}
	}
	return envIDs, nil
}

// updateEnvConfig patches an env-config, dropping create-only fields Air rejects on PATCH and
// skipping placeholder ("unset") secrets that Air already holds so real secrets are never clobbered.
func (c *client) updateEnvConfig(ctx context.Context, id string, body, have object) error {
	existingSecrets := existingEnvKeys(have)
	patch := make(object, len(body))
	for k, v := range body {
		if k == "repositoryUrl" || k == "orgProjectId" {
			continue
		}
		if k == "variables" {
			if vars, ok := v.([]any); ok {
				filtered := make([]any, 0, len(vars))
				for _, item := range vars {
					m, _ := item.(map[string]any)
					if m["isSecret"] == true && stringOf(m["value"]) == unsetPlaceholder && existingSecrets[stringOf(m["key"])] {
						continue
					}
					filtered = append(filtered, item)
				}
				patch[k] = filtered
				continue
			}
		}
		patch[k] = v
	}
	if _, ok := body["instanceTypeKey"]; !ok && str(have, "instanceTypeKey") != "" {
		patch["instanceTypeKey"] = nil
	}
	return c.do(ctx, svcEnvConfigs, http.MethodPatch, "/env-configs"+seg(id), patch, nil)
}

func existingEnvKeys(have object) map[string]bool {
	keys := map[string]bool{}
	for _, field := range []string{"variables", "secrets"} {
		list, _ := have[field].([]any)
		for _, item := range list {
			if m, ok := item.(map[string]any); ok {
				if k := stringOf(m["key"]); k != "" {
					keys[k] = true
				}
			}
		}
	}
	return keys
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
