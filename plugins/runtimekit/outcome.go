package runtimekit

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

const outcomeFile = "outcome.json"

// WriteOutcome validates report and atomically writes outDir/outcome.json.
func WriteOutcome(outDir string, report core.OutcomeReport) error {
	if report.Outcome == "" {
		return errors.New("outcome report: outcome is required")
	}
	data, err := json.MarshalIndent(report, "", "  ")
	if err != nil {
		return fmt.Errorf("marshal outcome: %w", err)
	}
	if err := os.MkdirAll(outDir, 0o755); err != nil {
		return err
	}
	tmp, err := os.CreateTemp(outDir, ".outcome-*.tmp")
	if err != nil {
		return err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		return err
	}
	if err := tmp.Close(); err != nil {
		return err
	}
	return os.Rename(tmp.Name(), filepath.Join(outDir, outcomeFile))
}

// ReadOutcome reads outDir/outcome.json; it returns (nil, os.ErrNotExist) when absent.
func ReadOutcome(outDir string) (*core.OutcomeReport, error) {
	data, err := os.ReadFile(filepath.Join(outDir, outcomeFile))
	if errors.Is(err, os.ErrNotExist) {
		return nil, os.ErrNotExist
	}
	if err != nil {
		return nil, err
	}
	var r core.OutcomeReport
	if err := json.Unmarshal(data, &r); err != nil {
		return nil, fmt.Errorf("parse %s: %w", outcomeFile, err)
	}
	return &r, nil
}
