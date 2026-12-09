// Package redact masks secrets and signed URL parameters before they reach logs or chat.
package redact

import (
	"net/url"
	"regexp"
)

var patterns = []struct {
	re   *regexp.Regexp
	repl string
}{
	{regexp.MustCompile(`(?i)\bbearer\s+[A-Za-z0-9._~+/=-]+`), "Bearer [REDACTED]"},
	{regexp.MustCompile(`\bghp_[A-Za-z0-9]+`), "ghp_[REDACTED]"},
	{regexp.MustCompile(`\bgh[ousr]_[A-Za-z0-9]+`), "gh_[REDACTED]"},
	{regexp.MustCompile(`\bgithub_pat_[A-Za-z0-9_]+`), "github_pat_[REDACTED]"},
	{regexp.MustCompile(`\bxoxb-[A-Za-z0-9-]+`), "xoxb-[REDACTED]"},
	{regexp.MustCompile(`\bsk-[A-Za-z0-9_-]{16,}`), "sk-[REDACTED]"},
	{regexp.MustCompile(`\bperm:[^\s"',;]+`), "perm:[REDACTED]"},
	{regexp.MustCompile(`hooks\.slack\.com/triggers/[A-Za-z0-9/_-]+`), "hooks.slack.com/triggers/[REDACTED]"},
	{regexp.MustCompile(`hooks\.slack\.com/services/[A-Za-z0-9/_-]+`), "hooks.slack.com/services/[REDACTED]"},
	{regexp.MustCompile(`\b(?:AKIA|ASIA)[0-9A-Z]{16}\b`), "[REDACTED_AWS_KEY]"},
	{regexp.MustCompile(`(?i)\baws_secret_access_key\s*[=:]\s*[^\s"',;]+`), "aws_secret_access_key=[REDACTED]"},
	{regexp.MustCompile(`(?i)\b(?:X-Amz-Signature|X-Amz-Security-Token|X-Amz-Credential|sig|signature)=[^&\s"']*`), "[REDACTED_PARAM]"},
}

// String replaces every known secret pattern in s with a fixed placeholder.
func String(s string) string {
	for _, p := range patterns {
		s = p.re.ReplaceAllLiteralString(s, p.repl)
	}
	return s
}

// Value masks secrets in every string inside v, keeping its structured JSON shape.
func Value(v any) any {
	switch t := v.(type) {
	case string:
		return String(t)
	case map[string]any:
		out := make(map[string]any, len(t))
		for k, x := range t {
			out[k] = Value(x)
		}
		return out
	case map[string]string:
		out := make(map[string]string, len(t))
		for k, x := range t {
			out[k] = String(x)
		}
		return out
	case []any:
		out := make([]any, len(t))
		for i, x := range t {
			out[i] = Value(x)
		}
		return out
	case []string:
		out := make([]string, len(t))
		for i, x := range t {
			out[i] = String(x)
		}
		return out
	default:
		return v
	}
}

// URL drops the query, fragment, and userinfo from raw, then redacts what remains.
// Signed URLs are only useful to their holder, so the query is removed entirely.
func URL(raw string) string {
	u, err := url.Parse(raw)
	if err != nil {
		return String(raw)
	}
	u.RawQuery = ""
	u.Fragment = ""
	u.User = nil
	return String(u.String())
}
