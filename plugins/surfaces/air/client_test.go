package air

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"testing"
)

func newTestClient(t *testing.T, h http.Handler) *client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &client{base: srv.URL, hc: srv.Client(), token: func(context.Context, service) (string, error) { return "tok", nil }}
}

// pagedServer answers the three list paths from items, two items per page by default.
type pagedServer struct {
	t     *testing.T
	limit int
	items map[string][]object
	keys  map[string]string
	calls int
}

func (s *pagedServer) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	s.calls++
	q := r.URL.Query()
	if got := q.Get("limit"); got != "100" {
		s.t.Errorf("limit = %q, want 100", got)
	}
	if r.URL.Path == "/air-backend/env-configs" && q.Get("orgProjectId") != "p1" {
		s.t.Errorf("orgProjectId = %q, want p1", q.Get("orgProjectId"))
	}
	all, ok := s.items[r.URL.Path]
	if !ok {
		s.t.Errorf("unexpected path %s", r.URL.Path)
		http.NotFound(w, r)
		return
	}
	from := 0
	if c := q.Get("cursor"); c != "" {
		from, _ = strconv.Atoi(c)
	}
	to := min(from+s.limit, len(all))
	body := object{s.keys[r.URL.Path]: all[from:to]}
	if to < len(all) {
		body["nextCursor"] = strconv.Itoa(to)
		body["hasMore"] = true
	}
	_ = json.NewEncoder(w).Encode(body)
}

func TestListPaginatesEveryEndpoint(t *testing.T) {
	s := &pagedServer{t: t, limit: 2, items: map[string][]object{
		"/air-automations-backend/api/v1/automations/project/p1": {{"name": "a"}, {"name": "b"}, {"name": "c"}},
		"/air-automations-backend/api/v1/bots/project/p1":        {{"name": "d"}, {"name": "e"}, {"name": "f"}},
		"/air-backend/env-configs":                               {{"name": "g"}, {"name": "h"}, {"name": "i"}},
	}, keys: map[string]string{
		"/air-automations-backend/api/v1/automations/project/p1": "automations",
		"/air-automations-backend/api/v1/bots/project/p1":        "bots",
		"/air-backend/env-configs":                               "envConfigs",
	}}
	c := newTestClient(t, s)
	ctx := context.Background()
	cases := []struct {
		name string
		list func() ([]object, error)
		want []string
	}{
		{"automations", func() ([]object, error) { return c.listAutomations(ctx, "p1") }, []string{"a", "b", "c"}},
		{"bots", func() ([]object, error) { return c.listBots(ctx, "p1") }, []string{"d", "e", "f"}},
		{"env-configs", func() ([]object, error) { return c.listEnvConfigs(ctx, "p1") }, []string{"g", "h", "i"}},
	}
	for _, tc := range cases {
		before := s.calls
		got, err := tc.list()
		if err != nil {
			t.Fatalf("%s: %v", tc.name, err)
		}
		var names []string
		for _, it := range got {
			names = append(names, fmt.Sprint(it["name"]))
		}
		if !reflect.DeepEqual(names, tc.want) {
			t.Errorf("%s = %v, want %v", tc.name, names, tc.want)
		}
		if n := s.calls - before; n != 2 {
			t.Errorf("%s took %d requests, want 2", tc.name, n)
		}
	}
}

func TestListAcceptsBareArray(t *testing.T) {
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if got := r.URL.Query().Get("limit"); got != "100" {
			t.Errorf("limit = %q, want 100", got)
		}
		_ = json.NewEncoder(w).Encode([]object{{"name": "one"}})
	}))
	got, err := c.listEnvConfigs(context.Background(), "")
	if err != nil || len(got) != 1 || got[0]["name"] != "one" {
		t.Fatalf("bare array list = %v, %v", got, err)
	}
}

func TestListStopsOnHasMoreWithoutCursor(t *testing.T) {
	calls := 0
	c := newTestClient(t, http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		_ = json.NewEncoder(w).Encode(object{"automations": []object{{"name": "a"}}, "hasMore": true, "nextCursor": ""})
	}))
	got, err := c.listAutomations(context.Background(), "p1")
	if err != nil || len(got) != 1 || calls != 1 {
		t.Fatalf("list = %v, %v after %d requests, want one page", got, err, calls)
	}
}
