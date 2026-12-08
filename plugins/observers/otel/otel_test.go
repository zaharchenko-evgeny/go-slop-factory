package obsotel

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/observerkit"
)

var traceparentRE = regexp.MustCompile(`^00-([0-9a-f]{32})-([0-9a-f]{16})-01$`)

type collector struct {
	mu      sync.Mutex
	traces  []map[string]any
	metrics []map[string]any
	headers []http.Header
	calls   atomic.Int64
}

func newCollector(t *testing.T) (*collector, *httptest.Server) {
	c := &collector{}
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		c.calls.Add(1)
		body, _ := io.ReadAll(r.Body)
		var doc map[string]any
		if err := json.Unmarshal(body, &doc); err != nil {
			t.Errorf("%s: invalid JSON: %v", r.URL.Path, err)
		}
		if ct := r.Header.Get("Content-Type"); ct != "application/json" {
			t.Errorf("content type %q", ct)
		}
		c.mu.Lock()
		c.headers = append(c.headers, r.Header.Clone())
		switch r.URL.Path {
		case "/v1/traces":
			c.traces = append(c.traces, doc)
		case "/v1/metrics":
			c.metrics = append(c.metrics, doc)
		default:
			t.Errorf("unexpected path %s", r.URL.Path)
		}
		c.mu.Unlock()
		w.WriteHeader(http.StatusOK)
	}))
	t.Cleanup(srv.Close)
	return c, srv
}

// get walks decoded JSON by map keys and slice indexes.
func get(v any, path ...any) any {
	for _, p := range path {
		switch k := p.(type) {
		case string:
			m, _ := v.(map[string]any)
			v = m[k]
		case int:
			s, _ := v.([]any)
			if k >= len(s) {
				return nil
			}
			v = s[k]
		}
	}
	return v
}

func attr(attrs any, key string) any {
	for _, a := range attrs.([]any) {
		if get(a, "key") == key {
			for _, v := range get(a, "value").(map[string]any) {
				return v
			}
		}
	}
	return nil
}

func spansByName(c *collector) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, doc := range c.traces {
		for _, rs := range get(doc, "resourceSpans").([]any) {
			for _, ss := range get(rs, "scopeSpans").([]any) {
				for _, s := range get(ss, "spans").([]any) {
					out[get(s, "name").(string)] = s.(map[string]any)
				}
			}
		}
	}
	return out
}

func metricsByName(c *collector) map[string]map[string]any {
	out := map[string]map[string]any{}
	for _, doc := range c.metrics {
		for _, m := range get(doc, "resourceMetrics", 0, "scopeMetrics", 0, "metrics").([]any) {
			out[get(m, "name").(string)] = m.(map[string]any)
		}
	}
	return out
}

func TestExportsTracesAndMetrics(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_HEADERS", "x-env=a%20b")
	c, srv := newCollector(t)
	obs, err := New("otel", map[string]any{
		"endpoint":     srv.URL + "/",
		"service_name": "test-factory",
		"headers":      map[string]any{"Authorization": "Bearer abc"},
	})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	at := time.Unix(1_700_000_000, 0)
	task := core.TaskRef{Tracker: "gh", ID: "42"}

	tickObs := core.TickObservation{Factory: "f", Task: task, EventKind: "task.updated", Stage: "dev", MatchedRules: 2, Effects: 1, Applied: 1, Duration: time.Second, At: at}
	tickCtx, endTick := obs.StartTick(ctx, tickObs)
	obs.ObserveEffect(tickCtx, core.EffectObservation{Factory: "f", Task: task, Key: "k1", Kind: "stage.set", Status: "precondition_failed", Err: "stale", At: at})
	obs.ObserveEffect(tickCtx, core.EffectObservation{Factory: "f", Task: task, Key: "k2", Kind: "comment.put", Status: "error", Err: "token ghp_secret123 rejected", At: at})
	endTick(tickObs)
	obs.ObserveStageTransition(ctx, core.StageTransitionObservation{Factory: "f", Task: task, FromStage: "dev", ToStage: "review", StageAge: 90 * time.Second, At: at})

	runCtx, env, end := obs.StartRun(ctx, core.RunStartObservation{RunID: "r1", Factory: "f", Task: task, Stage: "dev", Node: "implement", Agent: "claude", Model: "sonnet", At: at})
	// An effect observed under the run context joins the run trace.
	obs.ObserveEffect(runCtx, core.EffectObservation{Factory: "f", Task: task, Key: "k3", Kind: "pr.open", Status: "applied", At: at})
	end(core.RunEndObservation{State: core.RunStateFailed, Note: "Bearer xyz leaked", Duration: 2 * time.Minute})
	end(core.RunEndObservation{State: core.RunStateSucceeded}) // second call ignored

	obs.(observerkit.EvalObserver).ObserveEval(ctx, observerkit.EvalObservation{Factory: "f", Evaluator: "harbor", Suite: "s", Candidate: "c", PassRate: 0.75, DeltaRate: 0.1, CostUSD: 1.25, At: at})

	if err := obs.Close(ctx); err != nil {
		t.Fatal(err)
	}

	c.mu.Lock()
	defer c.mu.Unlock()
	if len(c.traces) != 1 || len(c.metrics) != 1 {
		t.Fatalf("got %d trace and %d metric posts, want 1 each", len(c.traces), len(c.metrics))
	}
	for _, h := range c.headers {
		if h.Get("Authorization") != "Bearer abc" || h.Get("X-Env") != "a b" {
			t.Errorf("headers %v", h)
		}
	}
	if got := attr(get(c.traces[0], "resourceSpans", 0, "resource", "attributes"), "service.name"); got != "test-factory" {
		t.Errorf("trace service.name = %v", got)
	}
	if got := attr(get(c.metrics[0], "resourceMetrics", 0, "resource", "attributes"), "service.name"); got != "test-factory" {
		t.Errorf("metric service.name = %v", got)
	}

	spans := spansByName(c)
	if len(spans) != 5 {
		t.Fatalf("spans %v", spans)
	}
	hex32, hex16 := regexp.MustCompile(`^[0-9a-f]{32}$`), regexp.MustCompile(`^[0-9a-f]{16}$`)
	for name, s := range spans {
		if !hex32.MatchString(get(s, "traceId").(string)) || !hex16.MatchString(get(s, "spanId").(string)) {
			t.Errorf("%s: bad ids %v %v", name, s["traceId"], s["spanId"])
		}
	}

	tick := spans["tick task.updated"]
	if attr(tick["attributes"], "factory.stage") != "dev" || attr(tick["attributes"], "factory.task") != "gh:42" || attr(tick["attributes"], "factory.matched_rules") != "2" {
		t.Errorf("tick attrs %v", tick["attributes"])
	}
	if get(tick, "endTimeUnixNano") != "1700000001000000000" {
		t.Errorf("tick end %v", tick["endTimeUnixNano"])
	}

	if code := get(spans["effect stage.set"], "status", "code"); code != 1.0 {
		t.Errorf("precondition_failed status = %v, want ok", code)
	}
	if spans["effect stage.set"]["traceId"] != tick["traceId"] || spans["effect stage.set"]["parentSpanId"] != tick["spanId"] {
		t.Errorf("effect under tick ctx not parented to tick span: effect=%v tick=%v", spans["effect stage.set"], tick)
	}
	effErr := spans["effect comment.put"]
	if get(effErr, "status", "code") != 2.0 || get(effErr, "status", "message") != "token ghp_[REDACTED] rejected" {
		t.Errorf("error effect status %v", effErr["status"])
	}

	run := spans["run implement"]
	m := traceparentRE.FindStringSubmatch(env["TRACEPARENT"])
	if m == nil {
		t.Fatalf("TRACEPARENT %q", env["TRACEPARENT"])
	}
	if run["traceId"] != m[1] || run["spanId"] != m[2] {
		t.Errorf("run span %v/%v does not match TRACEPARENT %s", run["traceId"], run["spanId"], env["TRACEPARENT"])
	}
	if env["OTEL_EXPORTER_OTLP_ENDPOINT"] != srv.URL {
		t.Errorf("env endpoint %q", env["OTEL_EXPORTER_OTLP_ENDPOINT"])
	}
	ra := run["attributes"]
	if attr(ra, "factory.node") != "implement" || attr(ra, "factory.model") != "sonnet" || attr(ra, "factory.stage") != "dev" || attr(ra, "factory.run.state") != "failed" || attr(ra, "factory.run.note") != "Bearer [REDACTED] leaked" {
		t.Errorf("run attrs %v", ra)
	}
	if get(run, "status", "code") != 2.0 {
		t.Errorf("failed run status %v", run["status"])
	}
	inRun := spans["effect pr.open"]
	if inRun["traceId"] != m[1] || inRun["parentSpanId"] != m[2] {
		t.Errorf("effect under run ctx not parented: %v", inRun)
	}

	metrics := metricsByName(c)
	for _, n := range []string{"factory.ticks.total", "factory.effects.total", "factory.stage.transitions.total", "factory.stage.age.seconds", "factory.runs.total", "factory.run.duration.seconds", "factory.eval.pass_rate", "factory.eval.delta_rate", "factory.eval.cost.usd"} {
		if metrics[n] == nil {
			t.Errorf("missing metric %s", n)
		}
	}
	if v := get(metrics["factory.effects.total"], "sum", "dataPoints"); len(v.([]any)) != 3 {
		t.Errorf("effects series %v", v)
	}
	runs := get(metrics["factory.runs.total"], "sum", "dataPoints", 0)
	if get(runs, "asDouble") != 1.0 || attr(get(runs, "attributes"), "factory.node") != "implement" || attr(get(runs, "attributes"), "factory.run.state") != "failed" {
		t.Errorf("runs point %v", runs)
	}
	if get(metrics["factory.runs.total"], "sum", "isMonotonic") != true || get(metrics["factory.runs.total"], "sum", "aggregationTemporality") != 2.0 {
		t.Errorf("runs sum shape %v", metrics["factory.runs.total"])
	}
	dur := get(metrics["factory.run.duration.seconds"], "histogram", "dataPoints", 0)
	if get(dur, "count") != "1" || get(dur, "sum") != 120.0 {
		t.Errorf("duration point %v", dur)
	}
	if got := get(metrics["factory.stage.age.seconds"], "histogram", "dataPoints", 0, "sum"); got != 90.0 {
		t.Errorf("stage age %v", got)
	}
	if got := get(metrics["factory.eval.pass_rate"], "gauge", "dataPoints", 0, "asDouble"); got != 0.75 {
		t.Errorf("pass rate %v", got)
	}
	if got := get(metrics["factory.eval.delta_rate"], "gauge", "dataPoints", 0, "asDouble"); got != 0.1 {
		t.Errorf("delta rate %v", got)
	}
	if got := get(metrics["factory.eval.cost.usd"], "sum", "dataPoints", 0, "asDouble"); got != 1.25 {
		t.Errorf("eval cost %v", got)
	}
}

func TestNoEndpointMintsTraceparentWithoutHTTP(t *testing.T) {
	c, srv := newCollector(t)
	_ = srv
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	obs, err := New("otel", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	ctx := context.Background()
	_, endTick := obs.StartTick(ctx, core.TickObservation{EventKind: "x"})
	endTick(core.TickObservation{EventKind: "x"})
	runCtx, env, end := obs.StartRun(ctx, core.RunStartObservation{Node: "n"})
	if !traceparentRE.MatchString(env["TRACEPARENT"]) {
		t.Fatalf("TRACEPARENT %q", env["TRACEPARENT"])
	}
	if _, ok := env["OTEL_EXPORTER_OTLP_ENDPOINT"]; ok {
		t.Errorf("endpoint env leaked: %v", env)
	}
	// A nested run stays in the same trace.
	_, env2, _ := obs.StartRun(runCtx, core.RunStartObservation{Node: "m"})
	if traceparentRE.FindStringSubmatch(env2["TRACEPARENT"])[1] != traceparentRE.FindStringSubmatch(env["TRACEPARENT"])[1] {
		t.Errorf("nested run left the trace: %s vs %s", env2["TRACEPARENT"], env["TRACEPARENT"])
	}
	end(core.RunEndObservation{State: core.RunStateSucceeded})
	if err := obs.Close(ctx); err != nil {
		t.Fatal(err)
	}
	if n := c.calls.Load(); n != 0 {
		t.Errorf("%d HTTP calls without endpoint", n)
	}
}

func TestEndpointFromEnv(t *testing.T) {
	c, srv := newCollector(t)
	t.Setenv("MY_OTLP", srv.URL)
	obs, err := New("otel", map[string]any{"endpoint_env": "MY_OTLP"})
	if err != nil {
		t.Fatal(err)
	}
	obs.(observerkit.EvalObserver).ObserveEval(context.Background(), observerkit.EvalObservation{Suite: "s", PassRate: 1})
	_ = obs.Close(context.Background())
	if c.calls.Load() != 1 {
		t.Errorf("calls = %d, want 1 metrics post", c.calls.Load())
	}
}

func TestUnreachableCollectorFailsOpen(t *testing.T) {
	release := make(chan struct{})
	hang := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		select {
		case <-release:
		case <-r.Context().Done():
		}
	}))
	t.Cleanup(func() { close(release); hang.Close() })
	refused := httptest.NewServer(http.NotFoundHandler())
	refusedURL := refused.URL
	refused.Close()

	for name, endpoint := range map[string]string{"hanging": hang.URL, "refused": refusedURL} {
		t.Run(name, func(t *testing.T) {
			obs, err := New("otel", map[string]any{"endpoint": endpoint, "timeout": "100ms"})
			if err != nil {
				t.Fatal(err)
			}
			ctx := context.Background()
			startObs := time.Now()
			for range flushBatch + 10 { // also trips the background flush
				_, endTick := obs.StartTick(ctx, core.TickObservation{EventKind: "x", Err: "boom"})
				endTick(core.TickObservation{EventKind: "x", Err: "boom"})
			}
			_, env, end := obs.StartRun(ctx, core.RunStartObservation{Node: "n"})
			end(core.RunEndObservation{State: core.RunStateSucceeded})
			if d := time.Since(startObs); d > 250*time.Millisecond {
				t.Errorf("observations blocked for %v", d)
			}
			if !traceparentRE.MatchString(env["TRACEPARENT"]) {
				t.Errorf("TRACEPARENT %q", env["TRACEPARENT"])
			}
			startClose := time.Now()
			if err := obs.Close(ctx); err != nil {
				t.Errorf("Close: %v", err)
			}
			// Background flush + final traces + metrics posts, each capped at the timeout.
			if d := time.Since(startClose); d > time.Second {
				t.Errorf("Close took %v", d)
			}
			_ = obs.Close(ctx) // idempotent
		})
	}
}

func TestInvalidTimeout(t *testing.T) {
	if _, err := New("otel", map[string]any{"timeout": "soon"}); err == nil {
		t.Fatal("want error for bad timeout")
	}
}

func TestPluginRegistersAdapter(t *testing.T) {
	r := core.NewRegistry()
	if err := Plugin().Register(r); err != nil {
		t.Fatal(err)
	}
	if Plugin().Name() != "observer-otel" {
		t.Errorf("name %q", Plugin().Name())
	}
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	o, err := r.NewObserver("telemetry", "otel", nil)
	if err != nil || o.Name() != "telemetry" {
		t.Fatalf("NewObserver: %v %v", o, err)
	}
}

func TestDistinctServiceInstanceIDsAndTraceparentInheritance(t *testing.T) {
	t.Setenv("OTEL_EXPORTER_OTLP_ENDPOINT", "")
	o1, err := New("otel", nil)
	if err != nil {
		t.Fatal(err)
	}
	o2, err := New("otel", nil)
	if err != nil {
		t.Fatal(err)
	}
	id1 := o1.(*Observer).instanceID
	id2 := o2.(*Observer).instanceID
	if id1 == "" || id2 == "" || id1 == id2 {
		t.Fatalf("expected distinct non-empty service.instance.id values, got %q and %q", id1, id2)
	}

	parentTrace := "0123456789abcdef0123456789abcdef"
	parentSpan := "1111222233334444"
	t.Setenv("TRACEPARENT", "00-"+parentTrace+"-"+parentSpan+"-01")
	_, env, end := o1.StartRun(context.Background(), core.RunStartObservation{Node: "dev"})
	end(core.RunEndObservation{State: core.RunStateSucceeded})
	parts := strings.Split(env["TRACEPARENT"], "-")
	if len(parts) != 4 || parts[1] != parentTrace || parts[2] == parentSpan {
		t.Fatalf("expected child TRACEPARENT inheriting trace %s with fresh span, got %q", parentTrace, env["TRACEPARENT"])
	}
}
