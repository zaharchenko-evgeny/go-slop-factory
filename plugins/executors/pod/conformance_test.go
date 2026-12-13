package pod

import (
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/kittest"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

func TestPodContainerKittest(t *testing.T) {
	kittest.RunContainer(t, func(t *testing.T, reuseTTL string) kittest.ContainerHarness {
		k := newFakeKube(t)
		long := false
		k.isLong = func(string) bool { return long }
		e := newExec(t, Config{Config: common.Config{Checkout: "container", Reuse: true, ReuseTTL: reuseTTL}, NetworkEnforced: true}, k)
		now := time.Date(2026, 12, 11, 9, 0, 0, 0, time.UTC)
		e.now = func() time.Time { return now }
		return kittest.ContainerHarness{
			Executor:    e,
			RunCmd:      func() runtimekit.AgentCmd { long = false; return runtimekit.AgentCmd{Binary: "true"} },
			LongCmd:     func() runtimekit.AgentCmd { long = true; return runtimekit.AgentCmd{Binary: "sleep"} },
			ReleaseLong: func(task string) { k.release(e.taskPod(task)) },
			SetShell: func(fn func(string, string) (string, error)) {
				k.shellOut = fn
			},
			TaskTarget: e.taskPod,
			Exists:     func(task string) bool { return k.pod(e.taskPod(task)) != nil },
			Creates:    func() int { return k.countCalls("create -f -") },
			Age:        func(d time.Duration) { now = now.Add(d) },
			Evictable:  true,
			Image:      "img",
		}
	})
}
