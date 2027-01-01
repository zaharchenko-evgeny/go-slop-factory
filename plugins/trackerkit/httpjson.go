package trackerkit

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"os"
	"strings"
	"time"
)

// HTTPError is a non-2xx response.
type HTTPError struct {
	Method, URL string
	Status      int
	Body        string
}

func (e *HTTPError) Error() string {
	return fmt.Sprintf("%s %s: HTTP %d: %s", e.Method, e.URL, e.Status, e.Body)
}

// Unwrap makes an answer that says the service is down count as a network failure, so the delivery stays
// pending and uses no attempt. A 500 can be the service's answer to this one request, so it does count.
func (e *HTTPError) Unwrap() error {
	switch e.Status {
	case http.StatusTooManyRequests, http.StatusBadGateway, http.StatusServiceUnavailable, http.StatusGatewayTimeout:
		return unavailable{}
	}
	return nil
}

// unavailable is a net.Error.
type unavailable struct{}

func (unavailable) Error() string   { return "the service is not available" }
func (unavailable) Timeout() bool   { return false }
func (unavailable) Temporary() bool { return true }

// Client is a minimal JSON-over-HTTP client with bearer auth.
type Client struct {
	BaseURL string
	Token   string
	HTTP    *http.Client
	Accept  string
}

// NewClient builds a client; the token is read from the env var tokenEnv (may be empty).
func NewClient(baseURL, defaultURL, tokenEnv string) *Client {
	if baseURL == "" {
		baseURL = defaultURL
	}
	tok := ""
	if tokenEnv != "" {
		tok = os.Getenv(tokenEnv)
	}
	return &Client{BaseURL: strings.TrimRight(baseURL, "/"), Token: tok, HTTP: &http.Client{Timeout: 30 * time.Second}, Accept: "application/json"}
}

// Do sends body (JSON-encoded when non-nil) and decodes a JSON response into out (when non-nil).
// It returns the response and an *HTTPError for non-2xx statuses; the response headers stay readable.
func (c *Client) Do(ctx context.Context, method, path string, body, out any) (*http.Response, error) {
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
	resp, err := c.HTTP.Do(req)
	if err != nil {
		return nil, err
	}
	defer resp.Body.Close()
	data, err := io.ReadAll(io.LimitReader(resp.Body, 32<<20))
	if err != nil {
		return resp, err
	}
	if resp.StatusCode < 200 || resp.StatusCode > 299 {
		return resp, &HTTPError{Method: method, URL: url, Status: resp.StatusCode, Body: strings.TrimSpace(string(data))}
	}
	if out != nil && len(bytes.TrimSpace(data)) > 0 {
		if err := json.Unmarshal(data, out); err != nil {
			return resp, fmt.Errorf("%s %s: decode response: %w", method, url, err)
		}
	}
	return resp, nil
}
