package runtimekit

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/redact"
)

// The files the record of a run keeps beside its output.log. RunReportsFile holds one RunReport per line;
// while the run lasts it is in the run's config dir.
const (
	RunPromptFile  = "prompt.md"
	RunReportsFile = "reports.jsonl"
)

// RunReport is one `factory outcome` or `factory do` an agent reported inside its run: what the agent
// handed in, and what came of it. It is a record for people and for the processes that improve the
// factory; no decision is made from it.
type RunReport struct {
	At      time.Time      `json:"at"`
	Kind    string         `json:"kind"` // ReportOutcome or ReportAction
	Name    string         `json:"name"`
	Note    string         `json:"note,omitempty"`
	Data    map[string]any `json:"data,omitempty"`
	Effects []string       `json:"effects,omitempty"`
	Result  string         `json:"result,omitempty"`
	Error   string         `json:"error,omitempty"`
}

// The kinds of a RunReport.
const (
	ReportOutcome = "outcome"
	ReportAction  = "action"
)

// Summary is the note of the report, else its summary field.
func (r RunReport) Summary() string {
	if r.Note != "" {
		return r.Note
	}
	s, _ := r.Data["summary"].(string)
	return s
}

// LastOutcome returns the last outcome of reports that was accepted, or false.
func LastOutcome(reports []RunReport) (RunReport, bool) {
	for i := len(reports) - 1; i >= 0; i-- {
		if r := reports[i]; r.Kind == ReportOutcome && r.Error == "" {
			return r, true
		}
	}
	return RunReport{}, false
}

// AppendRunReport adds r, with its secrets masked, to the reports file at path.
func AppendRunReport(path string, r RunReport) error {
	if err := redact.AppendJSONLine(nil, path, r); err != nil {
		return fmt.Errorf("record run report: %w", err)
	}
	return nil
}

// ReadRunReports reads the reports file at path; a missing file holds no reports. The agent can write
// to that file, so a line that is not a report is skipped.
func ReadRunReports(path string) ([]RunReport, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, fmt.Errorf("open run reports: %w", err)
	}
	defer f.Close()
	var out []RunReport
	err = eachLine(f, func(line []byte) {
		var r RunReport
		if json.Unmarshal(line, &r) == nil && r.Name != "" {
			out = append(out, r)
		}
	})
	return out, err
}

// eachLine calls fn for every line of r, however long the line is.
func eachLine(r io.Reader, fn func([]byte)) error {
	br := bufio.NewReader(r)
	for {
		line, err := br.ReadBytes('\n')
		if len(line) > 0 {
			fn(line)
		}
		if errors.Is(err, io.EOF) {
			return nil
		}
		if err != nil {
			return fmt.Errorf("read line: %w", err)
		}
	}
}
