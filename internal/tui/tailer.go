package tui

import (
	"errors"
	"io"
	"os"
	"strings"
)

const (
	maxTailLines     = 2000
	maxTailReadBytes = 256 * 1024
)

// LogTailer incrementally tails one agent run's output.log file.
type LogTailer struct {
	runID   string
	path    string
	offset  int64
	partial string
	lines   []string
}

// Target switches the tailer to runID/path, resetting buffered state if the run changed.
func (t *LogTailer) Target(runID, path string) {
	if t.runID == runID && t.path == path {
		return
	}
	t.runID = runID
	t.path = path
	t.offset = 0
	t.partial = ""
	t.lines = nil
}

// Poll reads any newly appended bytes from the target log file.
func (t *LogTailer) Poll() (changed bool, content string, err error) {
	if t.path == "" {
		return false, "", nil
	}
	f, err := os.Open(t.path)
	if err != nil {
		if errors.Is(err, os.ErrNotExist) {
			return false, t.String(), nil
		}
		return false, t.String(), err
	}
	defer f.Close()

	info, err := f.Stat()
	if err != nil {
		return false, t.String(), err
	}
	if info.Size() < t.offset {
		t.offset = 0
		t.partial = ""
		t.lines = nil
		changed = true
	}
	if info.Size() == t.offset {
		return changed, t.String(), nil
	}
	if t.offset == 0 && info.Size() > maxTailReadBytes {
		t.offset = info.Size() - maxTailReadBytes
	}
	if _, err := f.Seek(t.offset, io.SeekStart); err != nil {
		return false, t.String(), err
	}
	chunk, err := io.ReadAll(io.LimitReader(f, maxTailReadBytes))
	if err != nil {
		return false, t.String(), err
	}
	if len(chunk) == 0 {
		return changed, t.String(), nil
	}
	t.offset += int64(len(chunk))
	t.appendText(string(chunk))
	return true, t.String(), nil
}

func (t *LogTailer) appendText(chunk string) {
	combined := t.partial + strings.ReplaceAll(chunk, "\r\n", "\n")
	parts := strings.Split(combined, "\n")
	if len(parts) == 0 {
		return
	}
	t.partial = parts[len(parts)-1]
	for _, line := range parts[:len(parts)-1] {
		t.lines = append(t.lines, line)
	}
	if len(t.lines) > maxTailLines {
		t.lines = t.lines[len(t.lines)-maxTailLines:]
	}
}

// String returns the currently buffered log text.
func (t *LogTailer) String() string {
	if len(t.lines) == 0 {
		return t.partial
	}
	if t.partial == "" {
		return strings.Join(t.lines, "\n")
	}
	return strings.Join(t.lines, "\n") + "\n" + t.partial
}
