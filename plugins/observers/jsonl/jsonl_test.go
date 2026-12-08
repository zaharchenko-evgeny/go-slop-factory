package obsjsonl

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/observerkit"
)

func decodeLines(t *testing.T, data []byte) []observerkit.TelemetryRecord {
	t.Helper()
	var out []observerkit.TelemetryRecord
	sc := bufio.NewScanner(bytes.NewReader(data))
	for sc.Scan() {
		var r observerkit.TelemetryRecord
		if err := json.Unmarshal(sc.Bytes(), &r); err != nil {
			t.Fatalf("line %q is not JSON: %v", sc.Text(), err)
		}
		out = append(out, r)
	}
	return out
}

func TestPluginRegistersObserver(t *testing.T) {
	r := core.NewRegistry()
	if err := r.Register(Plugin()); err != nil {
		t.Fatalf("Register: %v", err)
	}
	if Plugin().Name() != "observer-jsonl" || !r.HasObserver("jsonl") {
		t.Fatal("jsonl observer not registered")
	}
	var buf bytes.Buffer
	o, err := r.NewObserver("telemetry", "jsonl", map[string]any{"writer": &buf})
	if err != nil || o.Name() != "telemetry" {
		t.Fatalf("NewObserver: %v %v", o, err)
	}
}

func TestWritesOneLinePerObservation(t *testing.T) {
	var buf bytes.Buffer
	o, _ := New("t", map[string]any{"writer": &buf})
	ctx := context.Background()
	at := time.Date(2026, 6, 1, 12, 0, 0, 0, time.UTC)
	task := core.TaskRef{Tracker: "gh", ID: "7"}

	_, endTick := o.StartTick(ctx, core.TickObservation{Factory: "f", Task: task, EventKind: "tick", Duration: 3 * time.Millisecond, At: at})
	endTick(core.TickObservation{Factory: "f", Task: task, EventKind: "tick", Duration: 3 * time.Millisecond, At: at})
	o.ObserveEffect(ctx, core.EffectObservation{Factory: "f", Key: "k", Kind: "stage.set", Status: "applied", At: at})
	o.ObserveStageTransition(ctx, core.StageTransitionObservation{Factory: "f", FromStage: "dev", ToStage: "review", StageAge: 90 * time.Minute, At: at})
	_, env, end := o.StartRun(ctx, core.RunStartObservation{RunID: "r1", Node: "implement", Model: "m", At: at})
	if env != nil {
		t.Fatalf("jsonl observer must not inject env, got %v", env)
	}
	// Large nanosecond durations must survive the redaction round trip exactly.
	end(core.RunEndObservation{RunID: "r1", Node: "implement", State: core.RunStateSucceeded, Outcome: "done",
		Duration: 1234567890123456789, At: at.Add(time.Minute)})
	o.(observerkit.EvalObserver).ObserveEval(ctx, observerkit.EvalObservation{Suite: "s", PassRate: 0.5, DeltaRate: -0.1})
	if err := o.Close(ctx); err != nil {
		t.Fatalf("Close: %v", err)
	}

	recs := decodeLines(t, buf.Bytes())
	var types []string
	for _, r := range recs {
		types = append(types, r.Type)
	}
	want := "tick,effect,stage_transition,run_start,run_end,eval"
	if strings.Join(types, ",") != want {
		t.Fatalf("types = %v, want %s", types, want)
	}
	if recs[0].Tick == nil || recs[0].Tick.Duration != 3*time.Millisecond || recs[0].Tick.Task != task {
		t.Fatalf("tick payload: %+v", recs[0].Tick)
	}
	if recs[2].Stage == nil || recs[2].Stage.StageAge != 90*time.Minute {
		t.Fatalf("stage payload: %+v", recs[2].Stage)
	}
	re := recs[4].RunEnd
	if re == nil || re.RunID != "r1" || re.Duration != 1234567890123456789 || !recs[4].At.Equal(at.Add(time.Minute)) {
		t.Fatalf("run_end payload: %+v at %v", re, recs[4].At)
	}
	if recs[5].At.IsZero() || recs[5].Eval == nil || recs[5].Eval.DeltaRate != -0.1 {
		t.Fatalf("eval record must be stamped with now: %+v", recs[5])
	}
	if recs[3].Effect != nil || recs[3].RunStart == nil {
		t.Fatalf("only the matching payload is set: %+v", recs[3])
	}
}

func TestRedactsSecretsKeepingValidJSON(t *testing.T) {
	var buf bytes.Buffer
	o, _ := New("t", map[string]any{"writer": &buf})
	o.ObserveEffect(context.Background(), core.EffectObservation{
		Key: "k", Kind: "comment.put", Status: "error",
		Err: `401 from api: Authorization: Bearer abc.def token perm:xyz"quoted ghp_SECRET123`,
	})
	line := buf.String()
	for _, secret := range []string{"abc.def", "perm:xyz", "ghp_SECRET123"} {
		if strings.Contains(line, secret) {
			t.Fatalf("secret %q leaked: %s", secret, line)
		}
	}
	recs := decodeLines(t, buf.Bytes())
	if len(recs) != 1 || !strings.Contains(recs[0].Effect.Err, "Bearer [REDACTED]") || !strings.Contains(recs[0].Effect.Err, `"quoted`) {
		t.Fatalf("redacted record: %+v", recs)
	}
}

func TestDefaultPathUnderFactoryState(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("FACTORY_STATE", filepath.Join(dir, "state"))
	o, _ := New("t", nil)
	o.(observerkit.EvalObserver).ObserveEval(context.Background(), observerkit.EvalObservation{Suite: "a"})
	o.(observerkit.EvalObserver).ObserveEval(context.Background(), observerkit.EvalObservation{Suite: "b"})
	data, err := os.ReadFile(filepath.Join(dir, "state", "telemetry.jsonl"))
	if err != nil {
		t.Fatalf("read default file: %v", err)
	}
	if recs := decodeLines(t, data); len(recs) != 2 || recs[1].Eval.Suite != "b" {
		t.Fatalf("appended records: %+v", recs)
	}

	t.Setenv("FACTORY_STATE", "")
	if DefaultPath() != filepath.Join(os.TempDir(), "telemetry.jsonl") {
		t.Fatalf("fallback path = %s", DefaultPath())
	}
}

func TestExplicitPath(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x", "t.jsonl")
	o, _ := New("t", map[string]any{"path": path})
	_, endTick := o.StartTick(context.Background(), core.TickObservation{EventKind: "e"})
	endTick(core.TickObservation{EventKind: "e"})
	if data, err := os.ReadFile(path); err != nil || len(decodeLines(t, data)) != 1 {
		t.Fatalf("explicit path not written: %v", err)
	}
}

func TestConcurrentWritesStayWholeLines(t *testing.T) {
	path := filepath.Join(t.TempDir(), "t.jsonl")
	o, _ := New("t", map[string]any{"path": path})
	var wg sync.WaitGroup
	for i := range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			o.ObserveEffect(context.Background(), core.EffectObservation{Key: strings.Repeat("k", i+1), Status: "applied"})
		}()
	}
	wg.Wait()
	data, _ := os.ReadFile(path)
	if recs := decodeLines(t, data); len(recs) != 50 {
		t.Fatalf("want 50 records, got %d", len(recs))
	}
}

type failWriter struct{}

func (failWriter) Write([]byte) (int, error) { return 0, errors.New("disk full") }

func TestCloseReportsWriteFailure(t *testing.T) {
	o, _ := New("t", map[string]any{"writer": failWriter{}})
	_, endTick := o.StartTick(context.Background(), core.TickObservation{})
	endTick(core.TickObservation{})
	if err := o.Close(context.Background()); err == nil || !strings.Contains(err.Error(), "disk full") {
		t.Fatalf("Close = %v, want disk full", err)
	}
}
