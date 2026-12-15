package air

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"time"
)

const (
	defaultTokenEnv = "AIR_API_TOKEN"
	// defaultTokenCmd mints a short-lived OAuth token per backend audience. It runs only when
	// neither the per-service nor the unified token variable is set.
	defaultTokenCmd = "jcp-mcp-bridge token --env prod --audience {audience}"
	defaultTokenTTL = 10 * time.Minute
	// tokenCmdTimeout bounds the mint so a hung network refresh cannot stall a command.
	tokenCmdTimeout = 30 * time.Second
)

// tokenEntry is a token the token command minted, with the end of its cache lifetime.
type tokenEntry struct {
	value   string
	expires time.Time
}

// token resolves the per-service token (extra.<svc>_token_env or AIR_<SVC>_TOKEN), falls back to
// the unified token (extra.token_env or AIR_API_TOKEN), and only then mints one with extra.token_cmd
// (default jcp-mcp-bridge) for the service audience, caching it for extra.token_ttl.
func (s *Surface) token(ctx context.Context, svc service) (string, error) {
	own := cmp.Or(s.extra(svc.extraKey), svc.tokenEnv)
	unified := cmp.Or(s.extra("token_env"), defaultTokenEnv)
	if t := cmp.Or(s.getenv(own), s.getenv(unified)); t != "" {
		return t, nil
	}
	noToken := fmt.Errorf("surface %q: no token for %s: set %s or %s", s.name, svc.label, own, unified)
	if t, ok := s.cachedToken(svc.label); ok {
		return t, nil
	}
	customCmd := s.extra("token_cmd")
	cmdStr := cmp.Or(customCmd, defaultTokenCmd)
	argv := strings.Fields(strings.ReplaceAll(cmdStr, "{audience}", svc.label))
	if cmdStr == "none" || len(argv) == 0 {
		return "", noToken
	}
	ctx, cancel := context.WithTimeout(ctx, tokenCmdTimeout)
	defer cancel()
	ec := exec.CommandContext(ctx, argv[0], argv[1:]...)
	if customCmd == "" {
		if env := s.pilotBridgeEnv(); len(env) > 0 {
			ec.Env = append(os.Environ(), env...)
		}
	}
	out, err := ec.Output()
	if err == nil {
		if t := strings.TrimSpace(string(out)); t != "" {
			s.storeToken(svc.label, t, s.tokenTTL)
			return t, nil
		}
		err = errors.New("empty output")
	}
	var exit *exec.ExitError
	if errors.As(err, &exit) {
		if hint := lastLine(exit.Stderr); hint != "" {
			err = fmt.Errorf("%w: %s", err, hint)
		}
	}
	return "", fmt.Errorf("%w (token command %q: %v)", noToken, argv[0], err)
}

// pilotBridgeEnv points default jcp-mcp-bridge calls at the pi-lot config directory when present:
// JetBrains Air's default "air" OAuth client lacks the air-automations-backend audience.
func (s *Surface) pilotBridgeEnv() []string {
	if s.getenv("JCP_MCP_CLIENT_ID") != "" || s.getenv("JCP_MCP_CONFIG_DIR") != "" {
		return nil
	}
	home, err := os.UserHomeDir()
	if err != nil || home == "" {
		return nil
	}
	dir := filepath.Join(home, ".config", "jcp-mcp-bridge-pilot")
	if _, err := os.Stat(filepath.Join(dir, "tokens.json")); err != nil {
		return nil
	}
	env := []string{
		"JCP_MCP_CLIENT_ID=pi-lot",
		"JCP_MCP_CONFIG_DIR=" + dir,
	}
	if s.getenv("JCP_MCP_REDIRECT_PATH") == "" {
		env = append(env, "JCP_MCP_REDIRECT_PATH=/oauth2redirect")
	}
	return env
}

// lastLine is the last non-empty line of a command's stderr, where the bridge prints its hint.
func lastLine(b []byte) string {
	lines := strings.Split(strings.TrimSpace(string(b)), "\n")
	for i := len(lines) - 1; i >= 0; i-- {
		if l := strings.TrimSpace(lines[i]); l != "" {
			return l
		}
	}
	return ""
}

// cachedToken returns a token the token command minted inside extra.token_ttl.
func (s *Surface) cachedToken(label string) (string, bool) {
	s.tokenMu.Lock()
	defer s.tokenMu.Unlock()
	e, ok := s.tokens[label]
	if !ok || !time.Now().Before(e.expires) {
		return "", false
	}
	return e.value, true
}

func (s *Surface) storeToken(label, value string, ttl time.Duration) {
	if ttl <= 0 {
		return
	}
	s.tokenMu.Lock()
	defer s.tokenMu.Unlock()
	s.tokens[label] = tokenEntry{value: value, expires: time.Now().Add(ttl)}
}

// parseTokenTTL reads extra.token_ttl: a duration string such as "10m", or 0 to mint on every call.
func parseTokenTTL(v any) (time.Duration, error) {
	if v == nil {
		return defaultTokenTTL, nil
	}
	if n, ok := v.(int); ok && n == 0 {
		return 0, nil
	}
	s, ok := v.(string)
	if !ok {
		return 0, fmt.Errorf("want a duration string such as \"10m\" or 0 to mint on every call, got %T", v)
	}
	d, err := time.ParseDuration(s)
	if err != nil {
		return 0, err
	}
	if d < 0 {
		return 0, errors.New("must not be negative")
	}
	return d, nil
}
