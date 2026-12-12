package orchestratorkit

import (
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/askkit"
)

func TestAgentRunLimit(t *testing.T) {
	cases := map[string]struct {
		limits core.LimitsConfig
		ask    askkit.AskPolicy
		want   time.Duration
	}{
		"no limit":       {want: 0},
		"workflow limit": {limits: core.LimitsConfig{RunTimeoutMinutes: 30}, want: 30 * time.Minute},
		"a waiting ask":  {limits: core.LimitsConfig{RunTimeoutMinutes: 30}, ask: askkit.AskPolicy{Enabled: true, WaitTimeout: 10 * time.Minute}, want: 40 * time.Minute},
		"a disabled ask": {limits: core.LimitsConfig{RunTimeoutMinutes: 30}, ask: askkit.AskPolicy{WaitTimeout: 10 * time.Minute}, want: 30 * time.Minute},
	}
	for name, tc := range cases {
		t.Run(name, func(t *testing.T) {
			if got := agentRunLimit(tc.limits, tc.ask); got != tc.want {
				t.Fatalf("agentRunLimit = %s, want %s", got, tc.want)
			}
		})
	}
}
