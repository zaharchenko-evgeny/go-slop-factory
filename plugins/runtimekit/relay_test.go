package runtimekit_test

import (
	"context"
	"errors"
	"io"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/runtimekit"
)

// relayed serves handle as the driver does and returns the socket in the target that the relay carries
// it to. connect may wrap the connection between the two sides.
func relayed(t *testing.T, handle func(context.Context, runtimekit.RunReport) (*core.TickResult, error)) (sock string, dropped chan error, drop func()) {
	t.Helper()
	host, stop, err := runtimekit.ServeRun(t.Context(), t.TempDir(), runtimekit.ReportHandler(handle))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(stop)
	sock = filepath.Join(t.TempDir(), "target.sock")
	ctx, cancel := context.WithCancel(t.Context())
	t.Cleanup(cancel)
	dropped = make(chan error, 1)
	go func() {
		dropped <- runtimekit.ServeRelay(ctx, host, func(ctx context.Context, in io.Reader, out io.Writer) error {
			return runtimekit.RunRelay(ctx, sock, in, out)
		})
	}()
	return sock, dropped, cancel
}

func TestRelayCarriesReportsAndRefusals(t *testing.T) {
	sock, _, _ := relayed(t, func(_ context.Context, r runtimekit.RunReport) (*core.TickResult, error) {
		if r.Name == "bad" {
			return nil, errors.New("no such outcome")
		}
		return &core.TickResult{Applied: 1, Event: core.Event{Key: r.Note}}, nil
	})
	var wg sync.WaitGroup
	for _, note := range []string{"one\nline", "two", strings.Repeat("long ", 300_000)} {
		wg.Go(func() {
			tick, err := runtimekit.SendReport(t.Context(), sock, runtimekit.RunReport{Kind: runtimekit.ReportOutcome, Name: "ok", Note: note})
			if err != nil || tick.Applied != 1 || tick.Event.Key != note {
				t.Errorf("a report of %d bytes got another answer: %v", len(note), err)
			}
		})
	}
	wg.Wait()
	if _, err := runtimekit.SendReport(t.Context(), sock, runtimekit.RunReport{Name: "bad"}); err == nil || err.Error() != "no such outcome" {
		t.Fatalf("err = %v, want the refusal of the driver", err)
	}
}

// An agent whose connection drops while the driver works must learn that it has no answer.
func TestRelayThatDropsFailsTheWaitingReport(t *testing.T) {
	arrived := make(chan struct{})
	sock, dropped, drop := relayed(t, func(ctx context.Context, _ runtimekit.RunReport) (*core.TickResult, error) {
		close(arrived)
		<-ctx.Done()
		return nil, ctx.Err()
	})
	go func() { <-arrived; drop() }()
	if _, err := runtimekit.SendReport(t.Context(), sock, runtimekit.RunReport{Name: "ok"}); err == nil {
		t.Fatal("the report succeeded without an answer")
	}
	select {
	case <-dropped:
	case <-time.After(5 * time.Second):
		t.Fatal("the relay still runs")
	}
}

func TestServeRunLeavesNoGoroutine(t *testing.T) {
	before := runtime.NumGoroutine()
	_, stop, err := runtimekit.ServeRun(context.Background(), t.TempDir(), nil)
	if err != nil {
		t.Fatal(err)
	}
	stop()
	for deadline := time.Now().Add(time.Second); runtime.NumGoroutine() > before && time.Now().Before(deadline); {
		time.Sleep(10 * time.Millisecond)
	}
	if got := runtime.NumGoroutine(); got > before {
		t.Fatalf("goroutines: before=%d after=%d", before, got)
	}
}

// The command that carries the relay may end at any time, and the driver must notice it.
func TestServeRelayEndsWithItsCommand(t *testing.T) {
	ctx, cancel := context.WithTimeout(t.Context(), 10*time.Second)
	defer cancel()
	err := runtimekit.ServeRelay(ctx, "unused", func(ctx context.Context, in io.Reader, out io.Writer) error {
		cmd := exec.CommandContext(ctx, "sh", "-c", "exit 3")
		cmd.Stdin, cmd.Stdout = in, out
		return cmd.Run()
	})
	var ee *exec.ExitError
	if !errors.As(err, &ee) || ee.ExitCode() != 3 {
		t.Fatalf("err = %v, want exit status 3", err)
	}
}
