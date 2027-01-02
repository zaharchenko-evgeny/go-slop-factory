package sandbox

import (
	"context"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/kittest"
)

func TestReportsReachTheDriverFromTheSandbox(t *testing.T) {
	for _, checkout := range []string{"host", "container"} {
		t.Run(checkout, func(t *testing.T) {
			b := &kittest.RelayBackend{}
			e := newExec(t, Config{Config: common.Config{Checkout: checkout}}, &fakeSBX{fn: func(ctx context.Context, args []string) (Result, error) {
				if isAgentExec(args) {
					<-ctx.Done()
					return Result{}, ctx.Err()
				}
				return Result{}, nil
			}})
			e.stream = b.Stream
			got := kittest.RunRelay(t, e, spec(t, "relay-sbx-"+checkout, core.NetworkPolicy{Mode: "none"}), b)
			if want := "exec -i factory-fx-relay-sbx-" + checkout + " /opt/factory/bin/factory relay /tmp/"; !strings.HasPrefix(got, want) {
				t.Errorf("relay = sbx %s, want %s...", got, want)
			}
		})
	}
}
