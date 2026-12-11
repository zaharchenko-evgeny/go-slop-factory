package github

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/statekit"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/trackerkit"
)

// doer is the request surface shared by the GitHub client and test doubles.
type doer interface {
	Do(ctx context.Context, method, path string, body, out any) (*http.Response, error)
}

// client is a JSON-over-HTTP client that revalidates GETs with ETags and keeps a
// short-lived PR snapshot cache. It is safe for concurrent use.
type client struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
	Accept  string
	cache   *cache
}

// ghCLIToken reuses the operator's `gh` login when the configured token env var is empty, so a local
// run is authenticated instead of sharing the anonymous API quota. Cached once per process.
func ghCLIToken() string {
	ghToken.Do(func() {
		out, err := exec.Command("gh", "auth", "token").Output()
		if err == nil {
			ghTokenValue = strings.TrimSpace(string(out))
		}
	})
	return ghTokenValue
}

var (
	ghToken      sync.Once
	ghTokenValue string
)

func newClient(baseURL, defaultURL, tokenEnv string, extra map[string]any) (*client, error) {
	if baseURL == "" {
		baseURL = defaultURL
	}
	tok := ""
	if tokenEnv != "" {
		tok = strings.TrimSpace(os.Getenv(tokenEnv))
		if tok == "" && strings.TrimRight(baseURL, "/") == defaultURL {
			tok = ghCLIToken()
		}
	}
	opts, err := cacheOptions(extra, baseURL, tok)
	if err != nil {
		return nil, err
	}
	return &client{
		BaseURL: strings.TrimRight(baseURL, "/"),
		Token:   tok,
		HTTP:    &http.Client{Timeout: 30 * time.Second},
		Accept:  "application/vnd.github+json",
		cache:   opts,
	}, nil
}

func cacheOptions(extra map[string]any, baseURL, token string) (*cache, error) {
	ttl := defaultCacheTTL
	if s := trackerkit.Str(extra["cache_ttl"]); s != "" {
		d, err := time.ParseDuration(s)
		if err != nil || d < 0 {
			return nil, fmt.Errorf("invalid cache_ttl %q", s)
		}
		ttl = d
	}
	entries := defaultCacheEntries
	if v, ok := extra["cache_entries"]; ok && v != nil {
		n, err := strconv.Atoi(strings.TrimSpace(fmt.Sprint(v)))
		if err != nil || n <= 0 {
			return nil, fmt.Errorf("invalid cache_entries %q", fmt.Sprint(v))
		}
		entries = n
	}
	root := trackerkit.Str(extra["cache_dir"])
	if root == "" {
		root = os.Getenv("FACTORY_GITHUB_CACHE_DIR")
	}
	if root == "" {
		root = defaultCacheRoot()
	}
	return newCache(filepath.Join(root, hashKey(baseURL+"\x00"+token)), entries, ttl), nil
}

func defaultCacheRoot() string {
	if base, err := statekit.BaseDir(); err == nil {
		return filepath.Join(base, "github-cache")
	}
	if dir, err := os.UserCacheDir(); err == nil {
		return filepath.Join(dir, "factory", "github-cache")
	}
	return filepath.Join(os.TempDir(), "factory-github-cache")
}

// Do sends body (JSON-encoded when non-nil) and decodes a JSON response into out.
// A GET with a cached validator sends If-None-Match; on 304 it decodes the cached
// body and returns a readable 200 response, so a revalidation costs no REST quota.
func (c *client) Do(ctx context.Context, method, path string, body, out any) (*http.Response, error) {
	var rd io.Reader
	if body != nil {
		b, err := json.Marshal(body)
		if err != nil {
			return nil, err
		}
		rd = bytes.NewReader(b)
	}
	url := c.BaseURL + path
	req, err := http.NewRequestWithContext(ctx, method, url, rd)
	if err != nil {
		return nil, err
	}
	req.Header.Set("Accept", c.Accept)
	if body != nil {
		req.Header.Set("Content-Type", "application/json")
	}
	if c.Token != "" {
		req.Header.Set("Authorization", "Bearer "+c.Token)
	}
	key := method + " " + url
	var cached *etagEntry
	if method == http.MethodGet && c.cache != nil {
		cached, _ = c.cache.getETag(key)
		if cached != nil {
			req.Header.Set("If-None-Match", cached.ETag)
		}
	}
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return resp, err
	}
	if resp.StatusCode == http.StatusNotModified && cached != nil {
		return cachedResponse(resp, cached, out, method, url)
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return resp, &trackerkit.HTTPError{Method: method, URL: url, Status: resp.StatusCode, Body: strings.TrimSpace(string(data))}
	}
	if c.cache != nil {
		if method == http.MethodGet {
			c.cache.putETag(key, resp.Header.Get("ETag"), data)
		} else if path != "/graphql" {
			c.cache.invalidateSnapshots()
		}
	}
	if out != nil && len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return resp, fmt.Errorf("%s %s: decode response: %w", method, url, err)
		}
	}
	return resp, nil
}

func cachedResponse(resp *http.Response, cached *etagEntry, out any, method, url string) (*http.Response, error) {
	if out != nil && len(bytes.TrimSpace(cached.Body)) > 0 {
		if err := json.Unmarshal(cached.Body, out); err != nil {
			return resp, fmt.Errorf("%s %s: decode cached response: %w", method, url, err)
		}
	}
	resp.StatusCode = http.StatusOK
	resp.Status = "200 OK"
	resp.Body = io.NopCloser(bytes.NewReader(cached.Body))
	return resp, nil
}

// getAll pages through a list endpoint, decoding each page into []T.
func getAll[T any](ctx context.Context, c doer, path string) ([]T, error) {
	var all []T
	sep := "?"
	if strings.Contains(path, "?") {
		sep = "&"
	}
	for page := 1; ; page++ {
		var chunk []T
		if _, err := c.Do(ctx, http.MethodGet, fmt.Sprintf("%s%sper_page=%d&page=%d", path, sep, perPage, page), nil, &chunk); err != nil {
			return nil, err
		}
		all = append(all, chunk...)
		if len(chunk) < perPage {
			return all, nil
		}
	}
}
