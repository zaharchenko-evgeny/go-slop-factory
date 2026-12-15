package air

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"maps"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"cmp"
	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

func (s *Surface) OpenRunStats(ctx context.Context, cw *core.CompiledWorkflow, _ core.DeliveryJournal) (core.RunStatsProvider, io.Closer, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, err
	}
	provider := s.cfg.RunStats
	if provider == "" && s.cfg.ProjectID != "" && cw.NeedsRunStats() {
		// Only auto-enable the Air REST run_stats provider when its token is present; Air
		// automation containers do not carry AIR_API_TOKEN. Explicit run_stats: air still fails closed.
		if s.getenv(cmp.Or(s.extra("token_env"), defaultTokenEnv)) != "" {
			provider = Type
		}
	}
	if provider == "" {
		return nil, nil, nil
	}
	extra := make(map[string]any, len(s.cfg.Extra)+1)
	maps.Copy(extra, s.cfg.Extra)
	if s.cfg.ProjectID != "" {
		extra["project_id"] = s.cfg.ProjectID
	}
	stats, err := s.reg.NewRunStats(provider, core.RunStatsConfig{Extra: extra})
	if err != nil {
		return nil, nil, err
	}
	closer, _ := stats.(io.Closer)
	return stats, closer, nil
}

const defaultUsagePath = "usage"

// RunStatsProvider queries the Air Cloud REST API for accumulated per-task run counts and spend.
//
// Contract (bearer token from extra.token_env or AIR_API_TOKEN):
//
//	GET /projects/{project}/{usage_path}?task={id}&tracker={tracker}&env={env}[&fix_node={node}...]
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
	projectID := cmp.Or(str("project_id"), os.Getenv("AIR_PROJECT_ID"))
	if projectID == "" {
		return nil, fmt.Errorf("run_stats %q: project_id is required (set extra.project_id or AIR_PROJECT_ID)", name)
	}
	if name == "" {
		name = Type
	}
	return &RunStatsProvider{
		name:      name,
		baseURL:   strings.TrimRight(cmp.Or(str("base_url"), os.Getenv("AIR_API_URL"), defaultBaseURL), "/"),
		projectID: projectID,
		tokenEnv:  cmp.Or(str("token_env"), defaultTokenEnv),
		usagePath: strings.TrimLeft(cmp.Or(str("usage_path"), defaultUsagePath), "/"),
		client:    &http.Client{Timeout: 15 * time.Second},
		getenv:    os.Getenv,
	}, nil
}

func (p *RunStatsProvider) Name() string { return p.name }

func (p *RunStatsProvider) TaskUsage(ctx context.Context, env string, task core.TaskRef, fixNodes []string) (core.TaskUsage, error) {
	token := p.getenv(p.tokenEnv)
	if token == "" {
		return core.TaskUsage{}, fmt.Errorf("run_stats %q: %s is not set", p.name, p.tokenEnv)
	}
	q := url.Values{}
	q.Set("task", task.ID)
	for _, node := range fixNodes {
		q.Add("fix_node", node)
	}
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
