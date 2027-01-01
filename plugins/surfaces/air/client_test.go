package air

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
)

func newTestClient(t *testing.T, h http.Handler) *client {
	t.Helper()
	srv := httptest.NewServer(h)
	t.Cleanup(srv.Close)
	return &client{base: srv.URL, hc: srv.Client(), token: func(context.Context, service) (string, error) { return "tok", nil }}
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
