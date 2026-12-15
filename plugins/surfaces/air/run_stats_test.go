package air_test

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/surfaces/air"
)

func TestAirRunStatsProviderQueriesRESTAPIAndFailsClosed(t *testing.T) {
	t.Setenv("TEST_AIR_TOKEN", "secret-tok")

	var gotPath, gotAuth, gotTask, gotTracker, gotEnv string
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		gotPath = r.URL.Path
		gotAuth = r.Header.Get("Authorization")
		gotTask = r.URL.Query().Get("task")
		gotTracker = r.URL.Query().Get("tracker")
		gotEnv = r.URL.Query().Get("env")
		if gotTask == "500" {
			http.Error(w, "upstream down", http.StatusBadGateway)
			return
		}
		_ = json.NewEncoder(w).Encode(core.TaskUsage{
			AgentRuns: 4,
			FixRounds: 2,
			TokensIn:  8000,
			TokensOut: 1200,
			CostUSD:   3.75,
		})
	}))
	defer srv.Close()

	reg := core.NewRegistry()
	if err := reg.Register(air.Plugin()); err != nil {
		t.Fatalf("Register: %v", err)
	}
	prov, err := reg.NewRunStats("air", core.RunStatsConfig{
		Extra: map[string]any{
			"project_id": "proj-1",
			"base_url":   srv.URL,
			"token_env":  "TEST_AIR_TOKEN",
		},
	})
	if err != nil {
		t.Fatalf("NewRunStats: %v", err)
	}

	got, err := prov.TaskUsage(context.Background(), "engine", core.TaskRef{Tracker: "issues", ID: "42"}, []string{"fix"})
	if err != nil {
		t.Fatalf("TaskUsage: %v", err)
	}
	if gotPath != "/projects/proj-1/usage" || gotAuth != "Bearer secret-tok" || gotTask != "42" || gotTracker != "issues" || gotEnv != "engine" {
		t.Fatalf("unexpected request: path=%q auth=%q task=%q tracker=%q env=%q", gotPath, gotAuth, gotTask, gotTracker, gotEnv)
	}
	if got.AgentRuns != 4 || got.FixRounds != 2 || got.TokensIn != 8000 || got.TokensOut != 1200 || got.CostUSD != 3.75 {
		t.Fatalf("unexpected usage: %+v", got)
	}

	// Non-2xx response must fail closed with an error.
	if _, err := prov.TaskUsage(context.Background(), "engine", core.TaskRef{Tracker: "issues", ID: "500"}, []string{"fix"}); err == nil || !strings.Contains(err.Error(), "502") {
		t.Fatalf("want HTTP 502 error, got %v", err)
	}
}

func TestOpenRunStatsSkipsAutoAirWithoutToken(t *testing.T) {
	e := newEnv(t)
	e.def.Workflow.Settings.Limits.FixRounds = 2
	cw, err := core.Compile(e.def, e.reg)
	if err != nil {
		t.Fatal(err)
	}
	t.Setenv("AIR_API_TOKEN", "")
	stats, closer, err := e.newSurface().OpenRunStats(context.Background(), cw, nil)
	if err != nil {
		t.Fatalf("OpenRunStats without token: %v", err)
	}
	if stats != nil || closer != nil {
		t.Fatalf("want nil stats without AIR_API_TOKEN, got %v", stats)
	}

	t.Setenv("AIR_API_TOKEN", "tok")
	stats, _, err = e.newSurface().OpenRunStats(context.Background(), cw, nil)
	if err != nil || stats == nil {
		t.Fatalf("want air run_stats when AIR_API_TOKEN is set, got stats=%v err=%v", stats, err)
	}
}
