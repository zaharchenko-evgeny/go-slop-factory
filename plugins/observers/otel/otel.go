// Package obsotel exports factory telemetry as OTLP/HTTP JSON (traces and metrics) using only the
// standard library. Without an endpoint it still mints W3C trace context for agent runs.
package obsotel

import (
	"bytes"
	"context"
	"crypto/rand"
	_ "embed"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/url"
	"os"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/observerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/redact"
)

const (
	defaultEndpointEnv = "OTEL_EXPORTER_OTLP_ENDPOINT"
	headersEnv         = "OTEL_EXPORTER_OTLP_HEADERS"
	defaultService     = "go-slop-factory"
	defaultTimeout     = 2 * time.Second
	flushInterval      = 5 * time.Second
	flushBatch         = 256
	// shortcut: spans beyond this are dropped while the collector is slow; raise it if drops show up.
	maxSpans = 4096
)

// Seconds buckets shared by duration and stage-age histograms (1s .. 1d).
var secondsBounds = []float64{1, 5, 15, 30, 60, 120, 300, 600, 1800, 3600, 7200, 14400, 43200, 86400}

// Plugin registers the "otel" observer adapter.
func Plugin() core.Plugin { return plugin{} }

type plugin struct{}

func (plugin) Name() string { return "observer-otel" }

//go:embed doc.md
var docMD string

func (plugin) Register(r *core.Registry) error {
	r.RegisterObserver("otel", New)
	core.RegisterProviderDoc(r, core.ProviderDoc{
		Kind:       core.DocKindObserver,
		Name:       "otel",
		ConfigPath: "factory.yaml: observers",
		Summary:    "Exports OTLP/HTTP JSON traces and metrics for factory ticks, runs, and evals.",
		Doc:        docMD,
	})
	return nil
}

// Observer buffers spans and cumulative metrics and posts them to an OTLP/HTTP collector.
type Observer struct {
	name       string
	endpoint   string // base URL without trailing slash; empty disables export
	service    string
	instanceID string
	pid        int
	headers    map[string]string
	timeout    time.Duration
	client     *http.Client
	start      time.Time

	mu      sync.Mutex
	spans   []span
	metrics map[string]*metric
	dirty   bool

	flushMu   sync.Mutex
	kick      chan struct{}
	stop      context.CancelFunc
	wg        sync.WaitGroup
	closeOnce sync.Once
}

// New builds the observer from cfg keys endpoint, endpoint_env, service_name, headers, timeout.
func New(name string, cfg map[string]any) (core.Observer, error) {
	o := &Observer{
		name:       name,
		service:    defaultService,
		instanceID: randHex(16),
		pid:        os.Getpid(),
		headers:    map[string]string{},
		timeout:    defaultTimeout,
		start:      time.Now(),
		metrics:    map[string]*metric{},
	}
	envName := defaultEndpointEnv
	if v, _ := cfg["endpoint_env"].(string); v != "" {
		envName = v
	}
	o.endpoint, _ = cfg["endpoint"].(string)
	if o.endpoint == "" {
		o.endpoint = os.Getenv(envName)
	}
	o.endpoint = strings.TrimRight(strings.TrimSpace(o.endpoint), "/")
	if v, _ := cfg["service_name"].(string); v != "" {
		o.service = v
	}
	for _, pair := range strings.Split(os.Getenv(headersEnv), ",") {
		k, v, ok := strings.Cut(pair, "=")
		if !ok || strings.TrimSpace(k) == "" {
			continue
		}
		if dec, err := url.QueryUnescape(strings.TrimSpace(v)); err == nil {
			v = dec
		}
		o.headers[strings.TrimSpace(k)] = strings.TrimSpace(v)
	}
	if h, ok := cfg["headers"].(map[string]any); ok {
		for k, v := range h {
			o.headers[k] = fmt.Sprint(v)
		}
	}
	switch v := cfg["timeout"].(type) {
	case nil:
	case string:
		d, err := time.ParseDuration(v)
		if err != nil || d <= 0 {
			return nil, fmt.Errorf("observer %s: invalid timeout %q", name, v)
		}
		o.timeout = d
	case time.Duration:
		if v > 0 {
			o.timeout = v
		}
	default:
		return nil, fmt.Errorf("observer %s: timeout must be a duration string", name)
	}
	if o.endpoint != "" {
		o.client = &http.Client{Timeout: o.timeout}
		o.kick = make(chan struct{}, 1)
		ctx, stop := context.WithCancel(context.Background())
		o.stop = stop
		o.wg.Add(1)
		go o.loop(ctx)
	}
	return o, nil
}

func (o *Observer) Name() string { return o.name }

func (o *Observer) enabled() bool { return o.endpoint != "" }

// ---- trace context ----

type spanCtxKey struct{}

type spanContext struct{ traceID, spanID string }

func randHex(n int) string {
	b := make([]byte, n)
	_, _ = rand.Read(b)
	return hex.EncodeToString(b)
}

func parentFrom(ctx context.Context) (spanContext, bool) {
	sc, ok := ctx.Value(spanCtxKey{}).(spanContext)
	return sc, ok
}

func parseTraceparent(raw string) (spanContext, bool) {
	parts := strings.Split(strings.TrimSpace(raw), "-")
	if len(parts) != 4 || len(parts[0]) != 2 || len(parts[1]) != 32 || len(parts[2]) != 16 || len(parts[3]) != 2 {
		return spanContext{}, false
	}
	if _, err := hex.DecodeString(parts[1]); err != nil {
		return spanContext{}, false
	}
	if _, err := hex.DecodeString(parts[2]); err != nil {
		return spanContext{}, false
	}
	if strings.Trim(parts[1], "0") == "" || strings.Trim(parts[2], "0") == "" {
		return spanContext{}, false
	}
	return spanContext{traceID: strings.ToLower(parts[1]), spanID: strings.ToLower(parts[2])}, true
}

// child returns a new span context in the parent's trace (from ctx or TRACEPARENT env)
// or a fresh trace, plus the parent span id.
func child(ctx context.Context) (sc spanContext, parent string) {
	if p, ok := parentFrom(ctx); ok {
		return spanContext{traceID: p.traceID, spanID: randHex(8)}, p.spanID
	}
	if p, ok := parseTraceparent(os.Getenv("TRACEPARENT")); ok {
		return spanContext{traceID: p.traceID, spanID: randHex(8)}, p.spanID
	}
	return spanContext{traceID: randHex(16), spanID: randHex(8)}, ""
}

// traceparent formats sc as a W3C traceparent header value.
func (sc spanContext) traceparent() string { return "00-" + sc.traceID + "-" + sc.spanID + "-01" }

// ---- observations ----

func (o *Observer) StartTick(ctx context.Context, obs core.TickObservation) (context.Context, func(core.TickObservation)) {
	sc, parent := child(ctx)
	if !o.enabled() {
		return context.WithValue(ctx, spanCtxKey{}, sc), func(core.TickObservation) {}
	}
	var once sync.Once
	end := func(fin core.TickObservation) {
		once.Do(func() {
			result := "ok"
			if fin.Err != "" {
				result = "error"
			}
			attrs := base(fin.Factory, fin.Environment, fin.Task)
			attrs["factory.event_kind"] = fin.EventKind
			attrs["factory.stage"] = fin.Stage
			attrs["factory.result"] = result
			attrs["factory.dry_run"] = fmt.Sprint(fin.DryRun)
			spanAttrs := clone(attrs)
			spanAttrs["factory.event_key"] = fin.EventKey
			spanAttrs["factory.matched_rules"] = fin.MatchedRules
			spanAttrs["factory.effects"] = fin.Effects
			spanAttrs["factory.applied"] = fin.Applied
			o.addSpan("tick "+fin.EventKind, sc, parent, fin.At, fin.At.Add(fin.Duration), spanAttrs, fin.Err)
			o.add("factory.ticks.total", kindSum, metricAttrs(attrs, "factory.name", "factory.event_kind", "factory.result", "factory.dry_run"), 1, fin.At)
		})
	}
	return context.WithValue(ctx, spanCtxKey{}, sc), end
}

func (o *Observer) ObserveEffect(ctx context.Context, obs core.EffectObservation) {
	if !o.enabled() {
		return
	}
	attrs := base(obs.Factory, obs.Environment, obs.Task)
	attrs["factory.effect.kind"] = obs.Kind
	attrs["factory.effect.status"] = obs.Status
	spanAttrs := clone(attrs)
	spanAttrs["factory.effect.key"] = obs.Key
	spanAttrs["factory.effect.target_kind"] = obs.TargetKind
	errMsg := ""
	if obs.Status == "error" {
		errMsg = pickStr(obs.Err, "error")
	} else {
		spanAttrs["factory.error"] = redact.String(obs.Err) // precondition failures are not span errors
	}
	sc, parent := child(ctx)
	o.addSpan("effect "+obs.Kind, sc, parent, obs.At, obs.At.Add(obs.Duration), spanAttrs, errMsg)
	o.add("factory.effects.total", kindSum, metricAttrs(attrs, "factory.name", "factory.effect.kind", "factory.effect.status"), 1, obs.At)
}

func (o *Observer) ObserveStageTransition(_ context.Context, obs core.StageTransitionObservation) {
	if !o.enabled() {
		return
	}
	attrs := map[string]any{"factory.name": obs.Factory, "factory.from_stage": obs.FromStage, "factory.to_stage": obs.ToStage}
	o.add("factory.stage.transitions.total", kindSum, attrs, 1, obs.At)
	if obs.StageAge > 0 {
		o.add("factory.stage.age.seconds", kindHist, map[string]any{"factory.name": obs.Factory, "factory.stage": obs.FromStage}, obs.StageAge.Seconds(), obs.At)
	}
}

func (o *Observer) StartRun(ctx context.Context, obs core.RunStartObservation) (context.Context, map[string]string, func(core.RunEndObservation)) {
	sc, parent := child(ctx)
	env := map[string]string{"TRACEPARENT": sc.traceparent()}
	if !o.enabled() {
		return context.WithValue(ctx, spanCtxKey{}, sc), env, func(core.RunEndObservation) {}
	}
	env[defaultEndpointEnv] = o.endpoint
	started := obs.At
	if started.IsZero() {
		started = time.Now()
	}
	var once sync.Once
	end := func(e core.RunEndObservation) {
		once.Do(func() { o.endRun(sc, parent, obs, started, e) })
	}
	return context.WithValue(ctx, spanCtxKey{}, sc), env, end
}

func (o *Observer) endRun(sc spanContext, parent string, start core.RunStartObservation, started time.Time, e core.RunEndObservation) {
	ended := started.Add(e.Duration)
	if e.Duration <= 0 {
		ended = e.At
		if ended.IsZero() {
			ended = time.Now()
		}
	}
	attrs := base(start.Factory, start.Environment, start.Task)
	attrs["factory.node"] = start.Node
	attrs["factory.model"] = start.Model
	attrs["factory.agent"] = start.Agent
	attrs["factory.stage"] = start.Stage
	attrs["factory.run.state"] = string(e.State)
	spanAttrs := clone(attrs)
	spanAttrs["factory.run.id"] = string(start.RunID)
	spanAttrs["factory.harness"] = start.Harness
	spanAttrs["factory.executor"] = start.Executor
	spanAttrs["factory.run.outcome"] = e.Outcome
	spanAttrs["factory.run.exit_code"] = e.ExitCode
	spanAttrs["factory.run.note"] = redact.String(e.Note)
	errMsg := e.Err
	if errMsg == "" && (e.State == core.RunStateFailed || e.State == core.RunStateLost) {
		errMsg = string(e.State)
	}
	o.addSpan("run "+start.Node, sc, parent, started, ended, spanAttrs, errMsg)
	o.add("factory.runs.total", kindSum, metricAttrs(attrs, "factory.name", "factory.node", "factory.model", "factory.agent", "factory.run.state"), 1, ended)
	o.add("factory.run.duration.seconds", kindHist, metricAttrs(attrs, "factory.name", "factory.node", "factory.run.state"), ended.Sub(started).Seconds(), ended)
}

func (o *Observer) ObserveEval(_ context.Context, obs observerkit.EvalObservation) {
	if !o.enabled() {
		return
	}
	attrs := map[string]any{
		"factory.name":           obs.Factory,
		"factory.eval.evaluator": obs.Evaluator,
		"factory.eval.suite":     obs.Suite,
		"factory.eval.candidate": obs.Candidate,
		"factory.eval.baseline":  obs.Baseline,
	}
	at := obs.At.Add(obs.Duration)
	o.add("factory.eval.pass_rate", kindGauge, attrs, obs.PassRate, at)
	o.add("factory.eval.delta_rate", kindGauge, attrs, obs.DeltaRate, at)
	if obs.CostUSD > 0 {
		o.add("factory.eval.cost.usd", kindSum, attrs, obs.CostUSD, at)
	}
}

// Close stops the background exporter and flushes what is buffered. Export failures are dropped.
func (o *Observer) Close(ctx context.Context) error {
	if !o.enabled() {
		return nil
	}
	o.closeOnce.Do(func() {
		o.stop()
		o.wg.Wait()
		if ctx == nil {
			ctx = context.Background()
		}
		flushTimeout := max(5*time.Second, 2*o.timeout)
		flushCtx, cancel := context.WithTimeout(context.WithoutCancel(ctx), flushTimeout)
		defer cancel()
		o.flush(flushCtx)
	})
	return nil
}

func pickStr(a, b string) string {
	if a != "" {
		return a
	}
	return b
}

func base(factory, env string, task core.TaskRef) map[string]any {
	return map[string]any{"factory.name": factory, "factory.environment": env, "factory.task": task.String()}
}

func clone(m map[string]any) map[string]any {
	c := make(map[string]any, len(m))
	for k, v := range m {
		c[k] = v
	}
	return c
}

// metricAttrs keeps only low-cardinality keys for metric series.
func metricAttrs(m map[string]any, keys ...string) map[string]any {
	c := make(map[string]any, len(keys))
	for _, k := range keys {
		c[k] = m[k]
	}
	return c
}

// ---- buffering ----

type span struct {
	sc         spanContext
	parent     string
	name       string
	start, end time.Time
	attrs      map[string]any
	err        string
}

type metricKind int

const (
	kindSum metricKind = iota
	kindGauge
	kindHist
)

type metric struct {
	kind   metricKind
	series map[string]*series
}

type series struct {
	attrs  map[string]any
	value  float64 // sum total or last gauge value
	count  uint64
	sum    float64
	counts []uint64 // histogram bucket counts, len(secondsBounds)+1
	at     time.Time
}

func (o *Observer) addSpan(name string, sc spanContext, parent string, start, end time.Time, attrs map[string]any, errMsg string) {
	if start.IsZero() {
		start = time.Now()
	}
	if end.Before(start) {
		end = start
	}
	s := span{sc: sc, parent: parent, name: name, start: start, end: end, attrs: attrs, err: redact.String(errMsg)}
	o.mu.Lock()
	if len(o.spans) < maxSpans {
		o.spans = append(o.spans, s)
	}
	full := len(o.spans) >= flushBatch
	o.mu.Unlock()
	if full {
		select {
		case o.kick <- struct{}{}:
		default:
		}
	}
}

func (o *Observer) add(name string, kind metricKind, attrs map[string]any, v float64, at time.Time) {
	if at.IsZero() {
		at = time.Now()
	}
	key := seriesKey(attrs)
	o.mu.Lock()
	defer o.mu.Unlock()
	m := o.metrics[name]
	if m == nil {
		m = &metric{kind: kind, series: map[string]*series{}}
		o.metrics[name] = m
	}
	s := m.series[key]
	if s == nil {
		s = &series{attrs: attrs}
		if kind == kindHist {
			s.counts = make([]uint64, len(secondsBounds)+1)
		}
		m.series[key] = s
	}
	switch kind {
	case kindSum:
		s.value += v
	case kindGauge:
		s.value = v
	case kindHist:
		s.count++
		s.sum += v
		s.counts[sort.SearchFloat64s(secondsBounds, v)]++
	}
	s.at = at
	o.dirty = true
}

func seriesKey(attrs map[string]any) string {
	keys := make([]string, 0, len(attrs))
	for k := range attrs {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	var b strings.Builder
	for _, k := range keys {
		fmt.Fprintf(&b, "%s=%v\x00", k, attrs[k])
	}
	return b.String()
}

func (o *Observer) loop(ctx context.Context) {
	defer o.wg.Done()
	t := time.NewTicker(flushInterval)
	defer t.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		case <-o.kick:
		}
		o.flush(ctx)
	}
}

// flush posts buffered spans and the current cumulative metrics; failures drop the spans.
func (o *Observer) flush(ctx context.Context) {
	o.flushMu.Lock()
	defer o.flushMu.Unlock()
	o.mu.Lock()
	spans := o.spans
	o.spans = nil
	var metrics []any
	if o.dirty {
		metrics = o.metricsPayload()
		o.dirty = false
	}
	o.mu.Unlock()
	if len(spans) > 0 {
		_ = o.post(ctx, "/v1/traces", o.tracesPayload(spans))
	}
	if metrics != nil {
		if err := o.post(ctx, "/v1/metrics", o.wrapMetrics(metrics)); err != nil {
			o.mu.Lock()
			o.dirty = true // cumulative series: the next flush resends them
			o.mu.Unlock()
		}
	}
}

func (o *Observer) post(ctx context.Context, path string, payload any) error {
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	ctx, cancel := context.WithTimeout(ctx, o.timeout)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, o.endpoint+path, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range o.headers {
		req.Header.Set(k, v)
	}
	resp, err := o.client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	_, _ = io.Copy(io.Discard, io.LimitReader(resp.Body, 64<<10))
	if resp.StatusCode >= 300 {
		return fmt.Errorf("otlp %s: %s", path, resp.Status)
	}
	return nil
}

// ---- OTLP JSON encoding ----

func nanos(t time.Time) string { return fmt.Sprint(t.UnixNano()) }

func kvs(attrs map[string]any) []map[string]any {
	keys := make([]string, 0, len(attrs))
	for k, v := range attrs {
		if s, ok := v.(string); ok && s == "" {
			continue
		}
		keys = append(keys, k)
	}
	sort.Strings(keys)
	out := make([]map[string]any, 0, len(keys))
	for _, k := range keys {
		var val map[string]any
		switch v := attrs[k].(type) {
		case int:
			val = map[string]any{"intValue": fmt.Sprint(v)}
		case int64:
			val = map[string]any{"intValue": fmt.Sprint(v)}
		case float64:
			val = map[string]any{"doubleValue": v}
		case bool:
			val = map[string]any{"boolValue": v}
		default:
			val = map[string]any{"stringValue": fmt.Sprint(v)}
		}
		out = append(out, map[string]any{"key": k, "value": val})
	}
	return out
}

func (o *Observer) resource() map[string]any {
	return map[string]any{"attributes": kvs(map[string]any{
		"service.name":        o.service,
		"service.instance.id": o.instanceID,
		"process.pid":         o.pid,
	})}
}

var scope = map[string]any{"name": "github.com/zaharchenko-evgeny/go-slop-factory/plugins/observers/otel"}

func (o *Observer) tracesPayload(spans []span) map[string]any {
	out := make([]map[string]any, 0, len(spans))
	for _, s := range spans {
		status := map[string]any{"code": 1}
		if s.err != "" {
			status = map[string]any{"code": 2, "message": s.err}
		}
		j := map[string]any{
			"traceId":           s.sc.traceID,
			"spanId":            s.sc.spanID,
			"name":              s.name,
			"kind":              1,
			"startTimeUnixNano": nanos(s.start),
			"endTimeUnixNano":   nanos(s.end),
			"attributes":        kvs(s.attrs),
			"status":            status,
		}
		if s.parent != "" {
			j["parentSpanId"] = s.parent
		}
		out = append(out, j)
	}
	return map[string]any{"resourceSpans": []any{map[string]any{
		"resource":   o.resource(),
		"scopeSpans": []any{map[string]any{"scope": scope, "spans": out}},
	}}}
}

// metricsPayload must run under o.mu.
func (o *Observer) metricsPayload() []any {
	names := make([]string, 0, len(o.metrics))
	for n := range o.metrics {
		names = append(names, n)
	}
	sort.Strings(names)
	out := make([]any, 0, len(names))
	for _, n := range names {
		m := o.metrics[n]
		points := make([]any, 0, len(m.series))
		for _, s := range m.series {
			p := map[string]any{
				"attributes":        kvs(s.attrs),
				"startTimeUnixNano": nanos(o.start),
				"timeUnixNano":      nanos(s.at),
			}
			switch m.kind {
			case kindHist:
				counts := make([]string, len(s.counts))
				for i, c := range s.counts {
					counts[i] = fmt.Sprint(c)
				}
				p["count"] = fmt.Sprint(s.count)
				p["sum"] = s.sum
				p["bucketCounts"] = counts
				p["explicitBounds"] = secondsBounds
			default:
				p["asDouble"] = s.value
			}
			points = append(points, p)
		}
		j := map[string]any{"name": n}
		switch m.kind {
		case kindSum:
			j["sum"] = map[string]any{"dataPoints": points, "aggregationTemporality": 2, "isMonotonic": true}
		case kindGauge:
			j["gauge"] = map[string]any{"dataPoints": points}
		case kindHist:
			j["histogram"] = map[string]any{"dataPoints": points, "aggregationTemporality": 2}
		}
		out = append(out, j)
	}
	return out
}

func (o *Observer) wrapMetrics(metrics []any) map[string]any {
	return map[string]any{"resourceMetrics": []any{map[string]any{
		"resource":     o.resource(),
		"scopeMetrics": []any{map[string]any{"scope": scope, "metrics": metrics}},
	}}}
}

var _ core.Observer = (*Observer)(nil)
