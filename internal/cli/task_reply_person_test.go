package cli_test

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"
)

// hostedFactory is a factory on a remote surface with its tasks on a fake GitHub. It returns what the
// person's token wrote there.
func hostedFactory(t *testing.T) (dir string, written *[]string) {
	t.Helper()
	t.Setenv("FACTORY_STATE", t.TempDir())
	t.Setenv("FACTORY_RUN_ID", "")
	t.Setenv("ALICE_TOKEN", "alice-token")
	written = &[]string{}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /user", func(w http.ResponseWriter, _ *http.Request) { fmt.Fprint(w, `{"login":"alice","type":"User"}`) })
	mux.HandleFunc("POST /repos/o/r/issues/{n}/comments", func(w http.ResponseWriter, r *http.Request) {
		var b struct{ Body string }
		_ = json.NewDecoder(r.Body).Decode(&b)
		*written = append(*written, r.Header.Get("Authorization")+" "+r.PathValue("n")+" "+b.Body)
		fmt.Fprint(w, `{"id":7,"user":{"login":"alice","type":"User"},"created_at":"2026-01-02T03:04:05Z"}`)
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	dir = t.TempDir()
	for name, body := range map[string]string{
		"factory.yaml": strings.Replace(operatorFactory, "surfaces:\n  local: { type: local, executor: host }",
			"trackers:\n  gh: { adapter: github-issues, repo: o/r, url: \""+srv.URL+"\", reply_token_env: ALICE_TOKEN }\nsurfaces:\n  local: { type: remote }", 1),
		"workflow.yaml": operatorWorkflow,
	} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	return dir, written
}

// The token of the person stays on their machine, so the comment is not forwarded.
func TestReplyOnAHostedTrackerIsWrittenFromHere(t *testing.T) {
	dir, written := hostedFactory(t)
	surf := &remoteSurface{forwards: true}
	out, err := runRemote(t, surf, "-C", dir, "--json", "task", "reply", "gh:12", "use Postgres")
	if err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(surf.calls) != 0 || len(*written) != 1 || (*written)[0] != "Bearer alice-token 12 use Postgres" {
		t.Fatalf("forwarded %+v, written %q", surf.calls, *written)
	}
	if !strings.Contains(out, `"queued": true`) || !strings.Contains(out, `"author": "alice"`) {
		t.Fatalf("output %s", out)
	}
	if out, err := runRemote(t, surf, "-C", dir, "task", "reply", "--author", "bob", "12", "x"); err == nil || !strings.Contains(err.Error(), "account of your token") {
		t.Fatalf("--author: %v %s", err, out)
	}
	t.Setenv("FACTORY_RUN_ID", "run-1")
	if _, err := runRemote(t, surf, "-C", dir, "task", "reply", "12", "merge"); err == nil || !strings.Contains(err.Error(), "an agent in a run") {
		t.Fatalf("in a run: %v", err)
	}
	if len(*written) != 1 {
		t.Fatalf("written %q", *written)
	}
}

func TestReplyOnATrackerOfTheSurfaceIsForwarded(t *testing.T) {
	t.Setenv("FACTORY_STATE", t.TempDir())
	dir := t.TempDir()
	for name, body := range map[string]string{"factory.yaml": strings.Replace(operatorFactory, "type: local, executor: host", "type: remote", 1), "workflow.yaml": operatorWorkflow} {
		if err := os.WriteFile(filepath.Join(dir, name), []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
	}
	surf := &remoteSurface{forwards: true}
	if out, err := runRemote(t, surf, "-C", dir, "--json", "task", "reply", "T-1", "yes"); err != nil {
		t.Fatalf("%v\n%s", err, out)
	}
	if len(surf.calls) != 1 || strings.Join(surf.calls[0].Args, " ") != "--json task reply T-1 yes" {
		t.Fatalf("calls %+v", surf.calls)
	}
}
