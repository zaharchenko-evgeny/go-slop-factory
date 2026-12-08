package analyze

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"sort"
	"strconv"
	"strings"
)

// PrometheusMetrics are the factory series QueryPrometheus reads.
var PrometheusMetrics = []string{"factory_runs_total", "factory_effects_total", "factory_eval_pass_rate"}

// PrometheusSnapshot holds the current value of each queried metric, keyed by metric name.
type PrometheusSnapshot struct {
	URL     string                  `json:"url"`
	Metrics map[string][]PromSample `json:"metrics"`
}

// PromSample is one series of an instant-vector result.
type PromSample struct {
	Labels map[string]string `json:"labels"`
	Value  float64           `json:"value"`
}

// QueryPrometheus runs an instant query for each of PrometheusMetrics against baseURL.
func QueryPrometheus(ctx context.Context, baseURL string) (*PrometheusSnapshot, error) {
	base := strings.TrimRight(baseURL, "/")
	snap := &PrometheusSnapshot{URL: base, Metrics: map[string][]PromSample{}}
	for _, m := range PrometheusMetrics {
		samples, err := promQuery(ctx, base, m)
		if err != nil {
			return nil, fmt.Errorf("query %s: %w", m, err)
		}
		snap.Metrics[m] = samples
	}
	return snap, nil
}

func promQuery(ctx context.Context, base, query string) ([]PromSample, error) {
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, base+"/api/v1/query?query="+url.QueryEscape(query), nil)
	if err != nil {
		return nil, err
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	body, err := io.ReadAll(io.LimitReader(resp.Body, 8<<20))
	if err != nil {
		return nil, err
	}
	var out struct {
		Status string `json:"status"`
		Error  string `json:"error"`
		Data   struct {
			ResultType string `json:"resultType"`
			Result     []struct {
				Metric map[string]string `json:"metric"`
				Value  [2]any            `json:"value"`
			} `json:"result"`
		} `json:"data"`
	}
	if err := json.Unmarshal(body, &out); err != nil {
		return nil, fmt.Errorf("HTTP %d: decode response: %w", resp.StatusCode, err)
	}
	if resp.StatusCode != http.StatusOK || out.Status != "success" {
		return nil, fmt.Errorf("HTTP %d: %s %s", resp.StatusCode, out.Status, out.Error)
	}
	if out.Data.ResultType != "vector" {
		return nil, fmt.Errorf("unexpected result type %q", out.Data.ResultType)
	}
	samples := make([]PromSample, 0, len(out.Data.Result))
	for _, r := range out.Data.Result {
		s, _ := r.Value[1].(string)
		v, err := strconv.ParseFloat(s, 64)
		if err != nil {
			return nil, fmt.Errorf("bad sample value %v", r.Value[1])
		}
		delete(r.Metric, "__name__")
		samples = append(samples, PromSample{Labels: r.Metric, Value: v})
	}
	sort.Slice(samples, func(i, j int) bool { return labelKey(samples[i].Labels) < labelKey(samples[j].Labels) })
	return samples, nil
}

func labelKey(l map[string]string) string {
	keys := make([]string, 0, len(l))
	for k := range l {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "%s=%q,", k, l[k])
	}
	return b.String()
}
