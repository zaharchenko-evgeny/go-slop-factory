package github

import (
	"errors"
	"net"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

// limitedServer answers every request with handle and counts what it got.
func limitedServer(t *testing.T, handle http.HandlerFunc) (url string, calls *int) {
	t.Helper()
	t.Setenv("FACTORY_GITHUB_CACHE_DIR", t.TempDir())
	calls = new(int)
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		*calls++
		handle(w, r)
	}))
	t.Cleanup(srv.Close)
	return srv.URL, calls
}

func setLimit(w http.ResponseWriter, remaining int) {
	w.Header().Set("X-Ratelimit-Limit", "5000")
	w.Header().Set("X-Ratelimit-Remaining", strconv.Itoa(remaining))
	w.Header().Set("X-Ratelimit-Reset", strconv.FormatInt(time.Now().Add(time.Hour).Unix(), 10))
}

// A merge must never take threads it could not read for threads that are resolved.
func TestUnreadReviewThreadsFailThePR(t *testing.T) {
	for name, tc := range map[string]struct {
		status int
		body   string
		want   string // "" when the count is known
		n      int
	}{
		"server error":       {500, `{}`, "HTTP 500", 0},
		"forbidden":          {403, `{"message":"Resource not accessible"}`, "HTTP 403", 0},
		"error in the body":  {200, `{"data":null,"errors":[{"type":"FORBIDDEN","message":"no access"}]}`, "no access", 0},
		"limit in the body":  {200, `{"errors":[{"type":"RATE_LIMITED","message":"slow down"}]}`, "rate limit", 0},
		"no pull request":    {200, `{"data":{"repository":null}}`, "no pull request", 0},
		"no GraphQL":         {404, `{}`, "", 0},
		"none":               {200, `{"data":{"repository":{"pullRequest":{"reviewThreads":{"nodes":[]}}}}}`, "", 0},
		"more than one page": {200, `{"data":{"repository":{"pullRequest":{"reviewThreads":{"nodes":[{"isResolved":true}],"pageInfo":{"hasNextPage":true}}}}}}`, "", 1},
	} {
		t.Run(name, func(t *testing.T) {
			url, _ := limitedServer(t, func(w http.ResponseWriter, _ *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})
			v, err := NewVCS("gh", vcs.Config{URL: url})
			if err != nil {
				t.Fatal(err)
			}
			n, err := v.unresolvedThreadCount(t.Context(), "o/r", 7)
			if tc.want == "" && (err != nil || n != tc.n) {
				t.Fatalf("got %d, %v, want %d", n, err, tc.n)
			}
			if tc.want != "" && (err == nil || !strings.Contains(err.Error(), tc.want)) {
				t.Fatalf("error %v, want %q", err, tc.want)
			}
		})
	}
}

func TestGraphQLPathOnEnterpriseServer(t *testing.T) {
	var path string
	url, _ := limitedServer(t, func(w http.ResponseWriter, r *http.Request) {
		path = r.URL.Path
		_, _ = w.Write([]byte(`{"data":{}}`))
	})
	c, err := newClient(url+"/api/v3", defaultURL, "", nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := c.graphQL(t.Context(), "query{}", nil, nil); err != nil || path != "/api/graphql" {
		t.Fatalf("path %q, error %v", path, err)
	}
}

// Once GitHub refuses a token, no request goes out until the limit resets, and the error counts as a
// passing network error, so a delivery that meets it uses up no attempt.
func TestNoRequestsWhileRateLimited(t *testing.T) {
	for name, tc := range map[string]struct {
		refuse func(http.ResponseWriter)
		wait   time.Duration
	}{
		"primary limit": {func(w http.ResponseWriter) { setLimit(w, 0); w.WriteHeader(403) }, time.Hour},
		"retry after":   {func(w http.ResponseWriter) { w.Header().Set("Retry-After", "30"); w.WriteHeader(403) }, 30 * time.Second},
		"secondary limit": {func(w http.ResponseWriter) {
			w.WriteHeader(403)
			_, _ = w.Write([]byte("You have exceeded a secondary rate limit"))
		}, limitPause},
		"too many": {func(w http.ResponseWriter) { w.WriteHeader(429) }, limitPause},
	} {
		t.Run(name, func(t *testing.T) {
			url, calls := limitedServer(t, func(w http.ResponseWriter, _ *http.Request) { tc.refuse(w) })
			c, err := newClient(url, defaultURL, "", nil)
			if err != nil {
				t.Fatal(err)
			}
			for range 3 {
				_, err := c.Do(t.Context(), http.MethodGet, "/x", nil, nil)
				var limited *RateLimitError
				var netErr net.Error
				if !errors.As(err, &limited) || !errors.As(err, &netErr) {
					t.Fatalf("error %v, want a rate limit", err)
				}
				if left := time.Until(limited.Until); left > tc.wait || left < tc.wait-5*time.Second {
					t.Fatalf("waits %s, want %s", left, tc.wait)
				}
			}
			if *calls != 1 {
				t.Errorf("%d requests went out, want 1", *calls)
			}
		})
	}
}

// Polling stops before the limit does, so the tasks under way can still be read and written.
func TestPollingLeavesAReserve(t *testing.T) {
	left := 501
	url, calls := limitedServer(t, func(w http.ResponseWriter, _ *http.Request) {
		setLimit(w, left)
		_, _ = w.Write([]byte(`[]`))
	})
	tr, err := NewTracker("gh", trackerkit.Config{URL: url, Repo: "o/r"})
	if err != nil {
		t.Fatal(err)
	}
	poll := func() error { _, err := tr.Poll(t.Context(), nil, time.Now()); return err }
	if err := poll(); err != nil {
		t.Fatal(err)
	}
	left = 499
	if err := poll(); err != nil {
		t.Fatal(err)
	}
	before := *calls
	if err := poll(); err == nil || *calls != before {
		t.Fatalf("polled below the reserve: error %v, %d requests", err, *calls-before)
	}
	if _, err := tr.c.Do(t.Context(), http.MethodGet, "/repos/o/r/issues/1", nil, nil); err != nil {
		t.Fatalf("work under way was refused: %v", err)
	}
}

// A poll in which nothing changed must cost nothing: the request stays the same and GitHub answers 304.
func TestIdlePollIsFree(t *testing.T) {
	charged := 0
	url, calls := limitedServer(t, func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("If-None-Match") == `"same"` {
			w.WriteHeader(http.StatusNotModified)
			return
		}
		charged++
		w.Header().Set("ETag", `"same"`)
		if strings.HasSuffix(r.URL.Path, "/actions/runs") {
			_, _ = w.Write([]byte(`{"workflow_runs":[]}`))
			return
		}
		_, _ = w.Write([]byte(`[]`))
	})
	tr, err := NewTracker("gh", trackerkit.Config{URL: url, Repo: "o/r"})
	if err != nil {
		t.Fatal(err)
	}
	v, err := NewVCS("gh", vcs.Config{URL: url})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 5 {
		since := time.Now().Add(time.Duration(i) * time.Minute)
		if _, err := tr.Poll(t.Context(), nil, since); err != nil {
			t.Fatal(err)
		}
		if _, err := tr.ListActive(t.Context(), nil); err != nil {
			t.Fatal(err)
		}
		if _, err := v.PollEvents(t.Context(), repoSpec, since); err != nil {
			t.Fatal(err)
		}
	}
	if charged != 4 || *calls != 20 {
		t.Errorf("%d of %d requests were charged, want the first 4 of 20", charged, *calls)
	}
}
