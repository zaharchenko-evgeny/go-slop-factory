package selfdeliver_test

import (
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httptest"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// recorder logs every request as "METHOD path?query body" and answers like the services the Air
// surface talks to: lists are empty, creates return fresh ids.
type recorder struct {
	mu   sync.Mutex
	log  []string
	next map[string]int
}

func (r *recorder) ServeHTTP(w http.ResponseWriter, req *http.Request) {
	r.mu.Lock()
	defer r.mu.Unlock()
	raw, _ := io.ReadAll(req.Body)
	var body any
	if len(raw) > 0 {
		if err := json.Unmarshal(raw, &body); err != nil {
			body = string(raw)
		}
	}
	canon, _ := json.Marshal(body) // map keys come out sorted
	line := req.Method + " " + req.URL.RequestURI()
	if len(raw) > 0 {
		line += " " + string(canon)
	}
	r.log = append(r.log, line)
	id := func(p string) string {
		r.next[p]++
		return fmt.Sprintf("%s-%d", p, r.next[p])
	}
	reply := func(code int, v any) {
		w.WriteHeader(code)
		_ = json.NewEncoder(w).Encode(v)
	}
	p := req.URL.Path
	switch {
	case req.Method == http.MethodGet && strings.HasSuffix(p, "/labels"),
		req.Method == http.MethodGet && strings.HasSuffix(p, "/env-configs"):
		reply(200, []any{})
	case req.Method == http.MethodGet && strings.Contains(p, "/automations/"):
		reply(200, map[string]any{"automations": []any{}})
	case req.Method == http.MethodGet && strings.Contains(p, "/bots/"):
		reply(200, map[string]any{"bots": []any{}})
	case req.Method == http.MethodPost && strings.HasSuffix(p, "/env-configs"):
		reply(201, map[string]any{"id": id("env")})
	case req.Method == http.MethodPost && strings.HasSuffix(p, "/automations"):
		reply(201, map[string]any{"automationId": id("auto"), "automationSnapshotId": id("snap"), "paused": false})
	case req.Method == http.MethodPost && strings.HasSuffix(p, "/labels"):
		reply(201, map[string]any{})
	default:
		reply(200, map[string]any{})
	}
}

func (r *recorder) sorted() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	out := append([]string(nil), r.log...)
	sort.Strings(out)
	return out
}

// loopbackOnly makes the default transport refuse any host that is not 127.0.0.1.
func loopbackOnly(t *testing.T) {
	t.Helper()
	old := http.DefaultTransport
	t.Cleanup(func() { http.DefaultTransport = old })
	http.DefaultTransport = roundTripFunc(func(req *http.Request) (*http.Response, error) {
		if h, _, _ := net.SplitHostPort(req.URL.Host); h != "127.0.0.1" {
			return nil, fmt.Errorf("network access to %s refused in test", req.URL.Host)
		}
		return old.RoundTrip(req)
	})
}

type roundTripFunc func(*http.Request) (*http.Response, error)

func (f roundTripFunc) RoundTrip(r *http.Request) (*http.Response, error) { return f(r) }

func TestAirApplyGolden(t *testing.T) {
	loopbackOnly(t)
	airRec, ghRec := &recorder{next: map[string]int{}}, &recorder{next: map[string]int{}}
	airSrv, ghSrv := httptest.NewServer(airRec), httptest.NewServer(ghRec)
	defer airSrv.Close()
	defer ghSrv.Close()
	t.Setenv("AIR_API_TOKEN", "tok")
	t.Setenv("GH_TOKEN", "gh-tok")

	def, err := core.LoadDefinition(".")
	if err != nil {
		t.Fatal(err)
	}
	tr := def.Factory.Trackers["issues"]
	tr.Config["url"] = ghSrv.URL
	def.Factory.Trackers = map[string]core.ProviderConfig{"issues": tr}
	scfg := core.SurfaceConfig{Type: "air", Config: map[string]any{
		"project_id": "p1",
		"extra":      map[string]any{"base_url": airSrv.URL},
	}}
	def.Factory.Surfaces = map[string]core.SurfaceConfig{"air": scfg}

	surf, err := newRegistry(t).NewSurface("air", scfg)
	if err != nil {
		t.Fatalf("NewSurface: %v", err)
	}
	ctx := context.Background()
	plan, err := surf.Plan(ctx, def)
	if err != nil {
		t.Fatalf("Plan: %v", err)
	}
	if err := surf.Apply(ctx, def, plan); err != nil {
		t.Fatalf("Apply: %v", err)
	}
	out := map[string]any{"Plan": plan, "AirRequests": airRec.sorted(), "GitHubRequests": ghRec.sorted()}
	b, err := json.MarshalIndent(out, "", "  ")
	if err != nil {
		t.Fatal(err)
	}
	checkGolden(t, "testdata/air_apply_factory.golden.json", append(b, '\n'))
}
