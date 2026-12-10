package github

import (
	"context"
	"crypto/sha256"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

// etagCounter wraps a handler with GitHub-like ETag/304 behavior and counts requests.
type etagCounter struct {
	mu          sync.Mutex
	calls       map[string]int
	conditional map[string]int
	notModified int
}

func newETagCounter() *etagCounter {
	return &etagCounter{calls: map[string]int{}, conditional: map[string]int{}}
}

func (c *etagCounter) wrap(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		rec := httptest.NewRecorder()
		next.ServeHTTP(rec, r)
		data := rec.Body.Bytes()
		etag := fmt.Sprintf("%q", fmt.Sprintf("%x", sha256.Sum256(data)))
		key := r.Method + " " + r.URL.RequestURI()
		c.mu.Lock()
		c.calls[key]++
		if r.Header.Get("If-None-Match") != "" {
			c.conditional[key]++
		}
		if r.Header.Get("If-None-Match") == etag {
			c.notModified++
			c.mu.Unlock()
			w.Header().Set("ETag", etag)
			w.WriteHeader(http.StatusNotModified)
			return
		}
		c.mu.Unlock()
		for k, v := range rec.Header() {
			w.Header()[k] = v
		}
		w.Header().Set("ETag", etag)
		w.WriteHeader(rec.Code)
		_, _ = w.Write(data)
	})
}

func (c *etagCounter) total() int {
	c.mu.Lock()
	defer c.mu.Unlock()
	n := 0
	for _, v := range c.calls {
		n += v
	}
	return n
}

func newETagServer(t *testing.T) (*etagCounter, *fakeGHVCS, string) {
	t.Helper()
	f := &fakeGHVCS{heads: map[string]string{}, bodies: map[string]map[string]any{}}
	base := http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		f.mu.Lock()
		defer f.mu.Unlock()
		var body map[string]any
		_ = json.NewDecoder(r.Body).Decode(&body)
		f.bodies[r.Method+" "+r.URL.Path] = body
		f.route(w, r, body)
	})
	counter := newETagCounter()
	srv := httptest.NewServer(counter.wrap(base))
	t.Cleanup(srv.Close)
	t.Setenv("GH_CACHE_TEST_TOKEN", "tok")
	t.Setenv("FACTORY_GITHUB_CACHE_DIR", t.TempDir())
	return counter, f, srv.URL
}

func newCacheVCS(t *testing.T, url string, extra map[string]any) *VCS {
	t.Helper()
	opts := map[string]any{"cache_ttl": "0s"}
	for k, v := range extra {
		opts[k] = v
	}
	v, err := NewVCS("gh", vcs.Config{Adapter: vcsAdapter, URL: url, TokenEnv: "GH_CACHE_TEST_TOKEN", Extra: opts})
	if err != nil {
		t.Fatal(err)
	}
	return v
}

func TestReadPRRevalidatesWithETag(t *testing.T) {
	counter, f, url := newETagServer(t)
	v := newCacheVCS(t, url, nil)
	f.add("feat", "h1")
	first, err := v.ReadPR(context.Background(), repoSpec, "feat")
	if err != nil {
		t.Fatal(err)
	}
	second, err := v.ReadPR(context.Background(), repoSpec, "feat")
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("304 payload differs:\nfirst  %+v\nsecond %+v", first, second)
	}
	if counter.notModified == 0 {
		t.Fatal("second ReadPR did not revalidate with If-None-Match")
	}
	for key, n := range counter.calls {
		if !strings.HasPrefix(key, "GET ") || n < 2 {
			continue
		}
		if counter.conditional[key] != n-1 {
			t.Errorf("%s: conditional requests = %d, want %d", key, counter.conditional[key], n-1)
		}
	}
}

func TestPollEventsRevalidatesWithETag(t *testing.T) {
	t0 := time.Date(2026, 1, 2, 3, 4, 0, 0, time.UTC)
	base, _ := pollServer(t, t0)
	counter := newETagCounter()
	srv := httptest.NewServer(counter.wrap(base.Config.Handler))
	t.Cleanup(srv.Close)
	t.Setenv("GH_CACHE_TEST_TOKEN", "tok")
	t.Setenv("FACTORY_GITHUB_CACHE_DIR", t.TempDir())
	v, err := NewVCS("gh", vcs.Config{Adapter: vcsAdapter, URL: srv.URL, TokenEnv: "GH_CACHE_TEST_TOKEN", Extra: map[string]any{"cache_ttl": "0s"}})
	if err != nil {
		t.Fatal(err)
	}
	first, err := v.PollEvents(context.Background(), repoSpec, t0)
	if err != nil {
		t.Fatal(err)
	}
	second, err := v.PollEvents(context.Background(), repoSpec, t0)
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("poll events changed: %+v vs %+v", first, second)
	}
	if counter.notModified == 0 {
		t.Fatal("second PollEvents did not revalidate with If-None-Match")
	}
}

func TestGetAllRevalidatesEveryPage(t *testing.T) {
	counter := newETagCounter()
	mux := http.NewServeMux()
	mux.HandleFunc("GET /items", func(w http.ResponseWriter, r *http.Request) {
		var items []int
		if r.URL.Query().Get("page") == "1" {
			for i := 0; i < perPage; i++ {
				items = append(items, i)
			}
		} else {
			items = []int{perPage}
		}
		_ = json.NewEncoder(w).Encode(items)
	})
	srv := httptest.NewServer(counter.wrap(mux))
	t.Cleanup(srv.Close)
	c := &client{BaseURL: srv.URL, HTTP: srv.Client(), Accept: "application/json", cache: newCache(t.TempDir(), 10, 0)}
	for i := 0; i < 2; i++ {
		items, err := getAll[int](context.Background(), c, "/items")
		if err != nil || len(items) != perPage+1 {
			t.Fatalf("getAll = %d items, %v", len(items), err)
		}
	}
	pageCalls, pageConditions := 0, 0
	for key, n := range counter.calls {
		if strings.HasPrefix(key, "GET /items") {
			pageCalls += n
			pageConditions += counter.conditional[key]
		}
	}
	if pageCalls != 4 || pageConditions != 2 {
		t.Fatalf("page calls=%d conditional=%d, want 4 and 2", pageCalls, pageConditions)
	}
}

func TestETagCacheEvictsOldEntries(t *testing.T) {
	dir := t.TempDir()
	c := newCache(dir, 1, 0)
	c.putETag("a", `"a"`, []byte(`{"n":1}`))
	old := time.Now().Add(-time.Hour)
	if err := os.Chtimes(c.etagPath("a"), old, old); err != nil {
		t.Fatal(err)
	}
	c.putETag("b", `"b"`, []byte(`{"n":2}`))
	if _, ok := c.getETag("a"); ok {
		t.Fatal("oldest URL was not evicted")
	}
	if e, ok := c.getETag("b"); !ok || e.ETag != `"b"` {
		t.Fatalf("newest URL missing: %+v", e)
	}
}

func TestReadPRSnapshotCacheAvoidsRepeatedReads(t *testing.T) {
	counter, f, url := newETagServer(t)
	v := newCacheVCS(t, url, map[string]any{"cache_ttl": "1m"})
	f.add("feat", "h1")
	if _, err := v.ReadPR(context.Background(), repoSpec, "feat"); err != nil {
		t.Fatal(err)
	}
	firstCalls := counter.total()
	pr, err := v.ReadPR(context.Background(), repoSpec, "feat")
	if err != nil || pr.Head != "h1" {
		t.Fatalf("cached ReadPR = %+v, %v", pr, err)
	}
	if counter.total() != firstCalls {
		t.Fatalf("snapshot cache made %d extra calls", counter.total()-firstCalls)
	}
	f.prs[0].Head = "h2" // an external change is hidden until the TTL or a write
	if pr, _ = v.ReadPR(context.Background(), repoSpec, "feat"); pr.Head != "h1" {
		t.Fatalf("snapshot was not reused: %+v", pr)
	}
	if err := v.Apply(context.Background(), core.Effect{Kind: vcs.EffectPRMirrorStage, Target: target("feat"),
		Args: map[string]any{"value": "in-review"}}); err != nil {
		t.Fatal(err)
	}
	if pr, err = v.ReadPR(context.Background(), repoSpec, "feat"); err != nil || pr.Head != "h2" {
		t.Fatalf("write did not invalidate the snapshot: %+v, %v", pr, err)
	}
}

func TestReadPRSnapshotCacheExpires(t *testing.T) {
	counter, f, url := newETagServer(t)
	v := newCacheVCS(t, url, map[string]any{"cache_ttl": "20ms"})
	f.add("feat", "h1")
	if _, err := v.ReadPR(context.Background(), repoSpec, "feat"); err != nil {
		t.Fatal(err)
	}
	before := counter.total()
	f.prs[0].Head = "h2"
	time.Sleep(30 * time.Millisecond)
	pr, err := v.ReadPR(context.Background(), repoSpec, "feat")
	if err != nil || pr.Head != "h2" {
		t.Fatalf("expired snapshot = %+v, %v", pr, err)
	}
	if counter.total() <= before {
		t.Fatal("expired snapshot was not refreshed from REST")
	}
}

func TestReadPRSnapshotCacheIsSharedAcrossClients(t *testing.T) {
	counter, f, url := newETagServer(t)
	f.add("feat", "h1")
	first := newCacheVCS(t, url, map[string]any{"cache_ttl": "1m"})
	if _, err := first.ReadPR(context.Background(), repoSpec, "feat"); err != nil {
		t.Fatal(err)
	}
	before := counter.total()
	second := newCacheVCS(t, url, map[string]any{"cache_ttl": "1m"})
	pr, err := second.ReadPR(context.Background(), repoSpec, "feat")
	if err != nil || pr.Head != "h1" {
		t.Fatalf("cross-client snapshot = %+v, %v", pr, err)
	}
	if counter.total() != before {
		t.Fatalf("second client made %d REST calls", counter.total()-before)
	}
}

func TestReadPRCachesNoPRResult(t *testing.T) {
	counter, _, url := newETagServer(t)
	v := newCacheVCS(t, url, map[string]any{"cache_ttl": "1m"})
	pr, err := v.ReadPR(context.Background(), repoSpec, "feat")
	if err != nil || pr != nil || counter.total() != 1 {
		t.Fatalf("first no-PR read = %+v, %v, calls=%d", pr, err, counter.total())
	}
	if pr, err = v.ReadPR(context.Background(), repoSpec, "feat"); err != nil || pr != nil {
		t.Fatalf("second no-PR read = %+v, %v", pr, err)
	}
	if counter.total() != 1 {
		t.Fatalf("no-PR result was not cached: %d calls", counter.total())
	}
}

func TestCacheIsConcurrencySafe(t *testing.T) {
	c := newCache(t.TempDir(), 8, time.Minute)
	var wg sync.WaitGroup
	for i := 0; i < 16; i++ {
		wg.Add(1)
		go func(n int) {
			defer wg.Done()
			key := fmt.Sprintf("k%d", n%4)
			c.putETag(key, fmt.Sprintf("%q", key), []byte(`{"n":1}`))
			_, _ = c.getETag(key)
			c.putSnapshot(key, &vcs.PRFacts{Number: n})
			_, _ = c.getSnapshot(key)
			if n%8 == 0 {
				c.invalidateSnapshots()
			}
		}(i)
	}
	wg.Wait()
}

func TestConcurrentReadPRIsSafe(t *testing.T) {
	counter, f, url := newETagServer(t)
	v := newCacheVCS(t, url, nil)
	f.add("feat", "h1")
	var wg sync.WaitGroup
	for i := 0; i < 8; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			if pr, err := v.ReadPR(context.Background(), repoSpec, "feat"); err != nil || pr.Head != "h1" {
				t.Errorf("concurrent ReadPR = %+v, %v", pr, err)
			}
		}()
	}
	wg.Wait()
	if counter.notModified == 0 {
		t.Fatal("concurrent reads did not use conditional requests")
	}
}

func TestWriteInvalidatesSnapshotsAcrossClients(t *testing.T) {
	counter, f, url := newETagServer(t)
	f.add("feat", "h1")
	first := newCacheVCS(t, url, map[string]any{"cache_ttl": "1m"})
	if _, err := first.ReadPR(context.Background(), repoSpec, "feat"); err != nil {
		t.Fatal(err)
	}
	second := newCacheVCS(t, url, map[string]any{"cache_ttl": "1m"})
	if err := second.Apply(context.Background(), core.Effect{Kind: vcs.EffectPRMirrorStage, Target: target("feat"),
		Args: map[string]any{"value": "in-review"}}); err != nil {
		t.Fatal(err)
	}
	f.prs[0].Head = "h2"
	before := counter.total()
	pr, err := first.ReadPR(context.Background(), repoSpec, "feat")
	if err != nil || pr.Head != "h2" {
		t.Fatalf("cross-client invalidation = %+v, %v", pr, err)
	}
	if counter.total() <= before {
		t.Fatal("other client's write did not invalidate the snapshot")
	}
}
