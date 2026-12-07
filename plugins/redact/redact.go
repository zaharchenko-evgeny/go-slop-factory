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
	{regexp.MustCompile(`\bperm:[^\s"',;]+`), "perm:[REDACTED]"},
	{regexp.MustCompile(`\bxoxb-[A-Za-z0-9-]+`), "xoxb-[REDACTED]"},
	{regexp.MustCompile(`hooks\.slack\.com/triggers/[A-Za-z0-9/_-]+`), "hooks.slack.com/triggers/[REDACTED]"},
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
