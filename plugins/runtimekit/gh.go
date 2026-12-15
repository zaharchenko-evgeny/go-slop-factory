package runtimekit

import (
	"os/exec"
	"strings"
)

// GHAuthToken returns the token printed by `gh auth token`, or "" when the gh CLI is missing or
// logged out. Hosts use it to tell a credential the local gh login already supplies from a missing
// export. It runs no caching: a caller that probes repeatedly caches the result itself.
func GHAuthToken() string { return GHAuthTokenInDir("") }

// GHAuthTokenInDir runs `gh auth token` with dir as its working directory (when non-empty), so
// repo-scoped gh wrappers (such as JetBrains Air's per-checkout credential helper) resolve the
// token of that checkout's origin repository.
func GHAuthTokenInDir(dir string) string {
	cmd := exec.Command("gh", "auth", "token")
	if dir != "" {
		cmd.Dir = dir
	}
	out, err := cmd.Output()
	if err != nil {
		return ""
	}
	return strings.TrimSpace(string(out))
}
