package redact

import "testing"

func TestStringRedactsSecrets(t *testing.T) {
	tests := []struct{ name, in, want string }{
		{"bearer", "Authorization: Bearer abc.def-123", "Authorization: Bearer [REDACTED]"},
		{"github token", "token ghp_AbC123xyz", "token ghp_[REDACTED]"},
		{"github oauth", "tok gho_AbC123xyz", "tok gh_[REDACTED]"},
		{"github pat", "pat github_pat_11ABC_xyz99", "pat github_pat_[REDACTED]"},
		{"api key", "key sk-proj_1234567890abcdef", "key sk-[REDACTED]"},
		{"perm", "perm:write:abc123 ok", "perm:[REDACTED] ok"},
		{"slack bot", "xoxb-111-222-secret", "xoxb-[REDACTED]"},
		{"slack webhook", "https://hooks.slack.com/triggers/T0/B1/abc", "https://hooks.slack.com/triggers/[REDACTED]"},
		{"slack incoming", "https://hooks.slack.com/services/T0/B1/abc", "https://hooks.slack.com/services/[REDACTED]"},
		{"aws access key", "key AKIAABCDEFGHIJKLMNOP end", "key [REDACTED_AWS_KEY] end"},
		{"aws secret", "aws_secret_access_key=wJalr/XYZ", "aws_secret_access_key=[REDACTED]"},
		{"signed amz", "https://x/y?X-Amz-Signature=deadbeef&a=1", "https://x/y?[REDACTED_PARAM]&a=1"},
		{"sig param", `{"u":"https://x?sig=abc&n=2"}`, `{"u":"https://x?[REDACTED_PARAM]&n=2"}`},
		{"plain text untouched", "run finished in 3m", "run finished in 3m"},
		{"sigma word untouched", "assig=keep", "assig=keep"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			if got := String(tt.in); got != tt.want {
				t.Fatalf("String(%q) = %q, want %q", tt.in, got, tt.want)
			}
		})
	}
}

func TestValueRedactsNested(t *testing.T) {
	in := map[string]any{
		"msg":  "Bearer topsecret",
		"list": []any{"ghp_12345", 42},
	}
	out := Value(in).(map[string]any)
	if out["msg"] != "Bearer [REDACTED]" || out["list"].([]any)[0] != "ghp_[REDACTED]" || out["list"].([]any)[1] != 42 {
		t.Fatalf("Value = %#v", out)
	}
}

func TestURLDropsQueryAndUserinfo(t *testing.T) {
	got := URL("https://u:pw@air.example.com/runs/r1?X-Amz-Signature=abc#frag")
	want := "https://air.example.com/runs/r1"
	if got != want {
		t.Fatalf("URL = %q, want %q", got, want)
	}
}
