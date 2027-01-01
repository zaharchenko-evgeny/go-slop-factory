package github

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"
)

const (
	// maxConcurrent keeps the clients of one process together under GitHub's 100 concurrent requests.
	maxConcurrent = 20
	// reserve is the part of the hourly limit that polling leaves to work already under way.
	reserve = 0.1
	// limitPause is the wait after a limit whose answer does not say how long it lasts.
	limitPause = time.Minute

	graphQLPath = "/graphql"
)

// RateLimitError says that GitHub accepts no requests of this token until Until. It is a net.Error, so
// a delivery that meets it stays pending and uses up no attempt.
type RateLimitError struct{ Until time.Time }

func (e *RateLimitError) Error() string {
	return "GitHub rate limit reached, next request at " + e.Until.Local().Format("15:04:05")
}
func (e *RateLimitError) Timeout() bool   { return false }
func (e *RateLimitError) Temporary() bool { return true }

// budget follows the rate limits that GitHub reports. REST and GraphQL have one each.
type budget struct {
	slots chan struct{}

	mu      sync.Mutex
	windows map[string]*window
}

type window struct {
	limit, remaining int
	reset            time.Time
	blocked          time.Time // no request before
}

func newBudget() *budget {
	return &budget{slots: make(chan struct{}, maxConcurrent), windows: map[string]*window{"core": {}, "graphql": {}}}
}

func (b *budget) window(path string) *window {
	if path == graphQLPath {
		return b.windows["graphql"]
	}
	return b.windows["core"]
}

// begin waits for a free slot. It refuses a request that GitHub would: sending on while limited can
// get the token banned.
func (b *budget) begin(ctx context.Context, path string) (end func(), err error) {
	b.mu.Lock()
	until := b.window(path).blocked
	b.mu.Unlock()
	if time.Now().Before(until) {
		return nil, &RateLimitError{Until: until}
	}
	select {
	case b.slots <- struct{}{}:
		return func() { <-b.slots }, nil
	case <-ctx.Done():
		return nil, ctx.Err()
	}
}

// record reads the limits of a response and returns an error when it is a refusal because of one.
func (b *budget) record(path string, resp *http.Response, body []byte) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	w, now := b.window(path), time.Now()
	num := func(name string) (int, bool) {
		n, err := strconv.Atoi(resp.Header.Get(name))
		return n, err == nil
	}
	if limit, ok := num("X-Ratelimit-Limit"); ok {
		w.limit = limit
		w.remaining, _ = num("X-Ratelimit-Remaining")
		reset, _ := num("X-Ratelimit-Reset")
		w.reset = time.Unix(int64(reset), 0)
	}
	wait, hasWait := num("Retry-After")
	none := w.limit > 0 && w.remaining == 0 && w.reset.After(now)
	refused := resp.StatusCode == http.StatusTooManyRequests ||
		resp.StatusCode == http.StatusForbidden && (hasWait || none || strings.Contains(strings.ToLower(string(body)), "rate limit"))
	switch {
	case !refused:
		return nil
	case hasWait:
		w.blocked = now.Add(time.Duration(wait) * time.Second)
	case none:
		w.blocked = w.reset
	default:
		w.blocked = now.Add(limitPause)
	}
	return &RateLimitError{Until: w.blocked}
}

// block stops a kind of requests after an answer that reports the limit in its body.
func (b *budget) block(path string) error {
	b.mu.Lock()
	defer b.mu.Unlock()
	w := b.window(path)
	w.blocked = time.Now().Add(limitPause)
	if w.remaining == 0 && w.reset.After(w.blocked) {
		w.blocked = w.reset
	}
	return &RateLimitError{Until: w.blocked}
}

// spare returns an error when polling would use what is left for the work under way.
func (b *budget) spare() error {
	b.mu.Lock()
	defer b.mu.Unlock()
	w := b.windows["core"]
	if w.limit > 0 && float64(w.remaining) < reserve*float64(w.limit) && time.Now().Before(w.reset) {
		return fmt.Errorf("GitHub polling pauses until %s: less than %.0f%% of the %d requests an hour are left", w.reset.Local().Format("15:04:05"), 100*reserve, w.limit)
	}
	return nil
}

// graphQL runs one query and decodes its data. GitHub reports a failed query with status 200.
func (c *client) graphQL(ctx context.Context, query string, vars map[string]any, out any) error {
	var resp struct {
		Data   json.RawMessage `json:"data"`
		Errors []struct {
			Type    string `json:"type"`
			Message string `json:"message"`
		} `json:"errors"`
	}
	if _, err := c.Do(ctx, http.MethodPost, graphQLPath, map[string]any{"query": query, "variables": vars}, &resp); err != nil {
		return err
	}
	var errs []error
	for _, e := range resp.Errors {
		if e.Type == "RATE_LIMITED" || strings.Contains(strings.ToLower(e.Message), "rate limit") {
			return c.budget.block(graphQLPath)
		}
		errs = append(errs, errors.New(e.Message))
	}
	if err := errors.Join(errs...); err != nil {
		return fmt.Errorf("GraphQL: %w", err)
	}
	if out == nil {
		return nil
	}
	return json.Unmarshal(resp.Data, out)
}
