package air

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

const defaultUsagePath = "usage"

// RunStatsProvider queries the Air Cloud REST API for accumulated per-task run counts and spend.
//
// Contract (bearer token from extra.token_env or AIR_API_TOKEN):
//
//	GET /projects/{project}/{usage_path}?task={id}&tracker={tracker}&env={env}
//	  -> {"agent_runs":3,"fix_rounds":1,"tokens_in":1200,"tokens_out":400,"cost_usd":1.25}
type RunStatsProvider struct {
	name      string
	baseURL   string
	projectID string
	tokenEnv  string
	usagePath string
	client    *http.Client
	getenv    func(string) string
}

var _ core.RunStatsProvider = (*RunStatsProvider)(nil)

// NewRunStats constructs an Air REST RunStatsProvider from cfg.Extra
// ("project_id", "base_url", "token_env", "usage_path").
func NewRunStats(name string, cfg core.RunStatsConfig) (*RunStatsProvider, error) {
	str := func(k string) string {
		if cfg.Extra == nil {
			return ""
		}
		v, _ := cfg.Extra[k].(string)
		return v
	}
	projectID := firstNonEmpty(str("project_id"), os.Getenv("AIR_PROJECT_ID"))
	if projectID == "" {
		return nil, fmt.Errorf("run_stats %q: project_id is required (set extra.project_id or AIR_PROJECT_ID)", name)
	}
	if name == "" {
		name = Type
	}
	return &RunStatsProvider{
		name:      name,
		baseURL:   strings.TrimRight(firstNonEmpty(str("base_url"), os.Getenv("AIR_API_URL"), defaultBaseURL), "/"),
		projectID: projectID,
		tokenEnv:  firstNonEmpty(str("token_env"), defaultTokenEnv),
		usagePath: strings.TrimLeft(firstNonEmpty(str("usage_path"), defaultUsagePath), "/"),
		client:    &http.Client{Timeout: 15 * time.Second},
		getenv:    os.Getenv,
	}, nil
}

// RunStats constructs a RunStatsProvider using the Surface's project, base URL, token env, and HTTP client.
func (s *Surface) RunStats() (*RunStatsProvider, error) {
	extra := map[string]any{"project_id": s.cfg.ProjectID}
	for k, v := range s.cfg.Extra {
		extra[k] = v
	}
	rs, err := NewRunStats(Type, core.RunStatsConfig{Extra: extra})
	if err != nil {
		return nil, err
	}
	rs.client = s.client
	rs.getenv = s.getenv
	return rs, nil
}

func (p *RunStatsProvider) Name() string { return p.name }

func (p *RunStatsProvider) TaskUsage(ctx context.Context, env string, task core.TaskRef) (core.TaskUsage, error) {
	token := p.getenv(p.tokenEnv)
	if token == "" {
		return core.TaskUsage{}, fmt.Errorf("run_stats %q: %s is not set", p.name, p.tokenEnv)
	}
	q := url.Values{}
	q.Set("task", task.ID)
	if task.Tracker != "" {
		q.Set("tracker", task.Tracker)
	}
	if env != "" {
		q.Set("env", env)
	}
	endpoint := p.baseURL + "/projects/" + url.PathEscape(p.projectID) + "/" + p.usagePath + "?" + q.Encode()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, endpoint, nil)
	if err != nil {
		return core.TaskUsage{}, err
	}
	req.Header.Set("Authorization", "Bearer "+token)
	req.Header.Set("Accept", "application/json")
	resp, err := p.client.Do(req)
	if err != nil {
		return core.TaskUsage{}, fmt.Errorf("air GET %s: %w", endpoint, err)
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 1<<20))
	if err != nil {
		return core.TaskUsage{}, err
	}
	if resp.StatusCode >= 300 {
		return core.TaskUsage{}, fmt.Errorf("air GET %s: %s: %s", endpoint, resp.Status, strings.TrimSpace(string(body)))
	}
	var out core.TaskUsage
	if err := json.Unmarshal(body, &out); err != nil {
		return core.TaskUsage{}, fmt.Errorf("air usage decode: %w", err)
	}
	return out, nil
}
