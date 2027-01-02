package github

import (
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// A part in another repository of the owner becomes a sub-issue. Where GitHub refuses, the text of the part
// still names its parent, so nothing fails.
func TestLinkSubtaskMakesASubIssue(t *testing.T) {
	answer, asked := 201, ""
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Method == http.MethodGet && r.URL.Path == "/repos/o/web/issues/7" {
			_ = json.NewEncoder(w).Encode(map[string]any{"id": 4711, "number": 7})
			return
		}
		body, _ := io.ReadAll(r.Body)
		asked = r.Method + " " + r.URL.Path + " " + string(body)
		w.WriteHeader(answer)
		_, _ = w.Write([]byte("{}"))
	}))
	defer srv.Close()
	t.Setenv("GH_TEST_TOKEN", "tok")
	t.Setenv("FACTORY_GITHUB_CACHE_DIR", t.TempDir())
	tracker := func(name, repo string) *Tracker {
		tr, err := NewTracker(name, trackerkit.Config{Adapter: trackerAdapter, URL: srv.URL, Repo: repo, TokenEnv: "GH_TEST_TOKEN"})
		if err != nil {
			t.Fatal(err)
		}
		return tr
	}
	api, web := tracker("api", "o/api"), tracker("web", "o/web")
	for status, fails := range map[int]bool{201: false, 422: false, 404: false, 500: true} {
		answer, asked = status, ""
		if err := web.LinkSubtask(t.Context(), "7", api, "1"); (err != nil) != fails {
			t.Errorf("HTTP %d: err = %v", status, err)
		}
		if want := `POST /repos/o/api/issues/1/sub_issues {"sub_issue_id":4711}`; asked != want {
			t.Errorf("asked %q, want %q", asked, want)
		}
	}
}
