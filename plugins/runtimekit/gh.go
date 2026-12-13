package runtimekit

import (
	"os/exec"
	"strings"
)

// GHAuthToken returns the token printed by `gh auth token`, or "" when the gh CLI is missing or
// logged out. Hosts use it to tell a credential the local gh login already supplies from a missing
// export. It runs no caching: a caller that probes repeatedly caches the result itself.
func GHAuthToken() string {
	out, err := exec.Command("gh", "auth", "token").Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
