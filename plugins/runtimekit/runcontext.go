package runtimekit

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// RunContext stores the active run's target metadata written by `factory begin` so later
// agent-invoked commands such as `factory ask` do not need repeated --env/--task/--node flags.
type RunContext struct {
	Dir         string `json:"dir,omitempty"`
	Surface     string `json:"surface,omitempty"`
	Env         string `json:"env,omitempty"`
	Task        string `json:"task,omitempty"`
	Tracker     string `json:"tracker,omitempty"`
	Node        string `json:"node,omitempty"`
	LaunchStage string `json:"launch_stage,omitempty"`
}

// RunContextPath returns the path for storing RunContext for dir.
func RunContextPath(dir string) string {
	if p := os.Getenv("FACTORY_RUN_CONTEXT"); p != "" {
		return p
	}
	if out := os.Getenv("FACTORY_OUT"); out != "" {
		return filepath.Join(out, "run-context.json")
	}
	abs, err := filepath.Abs(dir)
	if err != nil {
		abs = dir
	}
	sum := sha256.Sum256([]byte(abs))
	return filepath.Join(os.TempDir(), "factory-run-context-"+hex.EncodeToString(sum[:6])+".json")
}

// WriteRunContext atomically writes rc for dir.
func WriteRunContext(dir string, rc RunContext) error {
	p := RunContextPath(dir)
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return fmt.Errorf("create run context dir: %w", err)
	}
	raw, err := json.Marshal(rc)
	if err != nil {
		return err
	}
	tmp := p + ".tmp"
	if err := os.WriteFile(tmp, raw, 0o600); err != nil {
		return fmt.Errorf("write run context: %w", err)
	}
	if err := os.Rename(tmp, p); err != nil {
		_ = os.Remove(tmp)
		return fmt.Errorf("install run context: %w", err)
	}
	return nil
}

// ReadRunContext reads the RunContext previously saved for dir.
func ReadRunContext(dir string) (RunContext, error) {
	raw, err := os.ReadFile(RunContextPath(dir))
	if err != nil {
		return RunContext{}, err
	}
	var rc RunContext
	if err := json.Unmarshal(raw, &rc); err != nil {
		return RunContext{}, fmt.Errorf("parse run context: %w", err)
	}
	return rc, nil
}
