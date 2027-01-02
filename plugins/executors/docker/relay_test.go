package docker

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/common"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/executors/kittest"
)

func TestReportsReachTheDriverFromTheContainer(t *testing.T) {
	for _, checkout := range []string{"host", "container"} {
		t.Run(checkout, func(t *testing.T) {
			b := &kittest.RelayBackend{}
			e, err := NewWithRunner("fx", Config{Image: "img", Config: common.Config{Checkout: checkout}}, func(ctx context.Context, args ...string) (Result, error) {
				if args[0] == "exec" && slices.Contains(args, kittest.RelayAgent) {
					<-ctx.Done()
					return Result{}, ctx.Err()
				}
				return Result{}, nil
			})
			if err != nil {
				t.Fatal(err)
			}
			e.stream = b.Stream
			got := kittest.RunRelay(t, e, spec(t, "relay-docker-"+checkout, core.NetworkPolicy{Mode: "none"}), b)
			if want := "exec -i factory-fx-relay-docker-" + checkout + " /opt/factory/bin/factory relay /tmp/"; !strings.HasPrefix(got, want) {
				t.Errorf("relay = docker %s, want %s...", got, want)
			}
		})
	}
}

func TestRelayEndsOnlyWithTheContainer(t *testing.T) {
	for msg, want := range map[string]bool{
		"Error response from daemon: No such container: x":                    true,
		"Error response from daemon: container abc is not running":            true,
		"exec: \"/opt/factory/bin/factory\": stat: no such file or directory": false,
		"signal: killed": false,
	} {
		if got := isStopped(errors.New(msg)); got != want {
			t.Errorf("isStopped(%q) = %v", msg, got)
		}
	}
}
