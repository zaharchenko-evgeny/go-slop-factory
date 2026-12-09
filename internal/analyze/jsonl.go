package analyze

import (
	"bufio"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"os"
	"strings"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/observerkit"
)

// LoadJSONL reads telemetry records. A missing file yields nil, nil; corrupt lines are skipped.
func LoadJSONL(path string) ([]observerkit.TelemetryRecord, error) {
	recs, _, err := LoadJSONLCount(path)
	return recs, err
}

// LoadJSONLCount is LoadJSONL that also reports how many corrupt lines it skipped.
func LoadJSONLCount(path string) ([]observerkit.TelemetryRecord, int, error) {
	f, err := os.Open(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, 0, nil
	}
	if err != nil {
		return nil, 0, fmt.Errorf("open telemetry: %w", err)
	}
	defer f.Close()
	var recs []observerkit.TelemetryRecord
	skipped := 0
	br := bufio.NewReader(f)
	for {
		line, rerr := br.ReadBytes('\n')
		if len(strings.TrimSpace(string(line))) > 0 {
			var r observerkit.TelemetryRecord
			if json.Unmarshal(line, &r) == nil && r.Type != "" {
				recs = append(recs, r)
			} else {
				skipped++
			}
		}
		if rerr == io.EOF {
			return recs, skipped, nil
		}
		if rerr != nil {
			return recs, skipped, fmt.Errorf("read telemetry: %w", rerr)
		}
	}
}
