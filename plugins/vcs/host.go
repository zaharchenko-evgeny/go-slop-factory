package vcs

import "strings"

// HostProvider names the code host behind a clone URL host: "github" or "gitlab" when the host name
// contains it (github.com, gitlab.example.com), else the host itself.
func HostProvider(host string) string {
	for _, name := range []string{"github", "gitlab"} {
		if strings.Contains(host, name) {
			return name
		}
	}
	return host
}
