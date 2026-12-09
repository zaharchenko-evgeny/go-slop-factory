package vcs

import "testing"

func TestHostProvider(t *testing.T) {
	for host, want := range map[string]string{
		"github.com": "github", "git.github.example.com": "github", "gitlab.example.com": "gitlab", "git.example.com": "git.example.com",
	} {
		if got := HostProvider(host); got != want {
			t.Errorf("HostProvider(%q) = %q, want %q", host, got, want)
		}
	}
}
