package redact

import "testing"

func TestStringRedactsSecrets(t *testing.T) {
	tests := []struct{ name, in, want string }{
		{"bearer", "Authorization: Bearer abc.def-123", "Authorization: Bearer [REDACTED]"},
		{"github token", "token ghp_AbC123xyz", "token ghp_[REDACTED]"},
		{"perm", "perm:write:abc123 ok", "perm:[REDACTED] ok"},
		{"slack bot", "xoxb-111-222-secret", "xoxb-[REDACTED]"},
		{"slack webhook", "https://hooks.slack.com/triggers/T0/B1/abc", "https://hooks.slack.com/triggers/[REDACTED]"},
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

func TestURLDropsQueryAndUserinfo(t *testing.T) {
	got := URL("https://u:pw@air.example.com/runs/r1?X-Amz-Signature=abc#frag")
	want := "https://air.example.com/runs/r1"
	if got != want {
		t.Fatalf("URL = %q, want %q", got, want)
	}
}
