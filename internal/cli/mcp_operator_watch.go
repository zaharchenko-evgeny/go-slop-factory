package cli

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"fmt"
	"strconv"

	"github.com/zaharchenko-evgeny/go-slop-factory/internal/ui"
)

func (o *operator) watch(ctx context.Context, in struct {
	Minutes    int  `json:"minutes"`
	Everything bool `json:"everything"`
}) (any, error) {
	minutes := min(cmp.Or(max(0, in.Minutes), operatorWatchMinutes), operatorWatchMaxMinutes)
	args := []string{"watch", "--once", "--cursor", o.cursor, "--timeout", strconv.Itoa(minutes) + "m"}
	if !in.Everything {
		args = append(args, "--attention")
	}
	for _, name := range o.only {
		args = append(args, "--only", name)
	}
	var out bytes.Buffer
	if err := o.run(ctx, &out, "", "", args...); err != nil {
		return nil, err
	}
	type event struct {
		Kind    string  `json:"kind"`
		Factory string  `json:"factory"`
		From    string  `json:"from,omitempty"`
		Error   string  `json:"error,omitempty"`
		Task    *opTask `json:"task,omitempty"`
	}
	events := []event{}
	dec := json.NewDecoder(&out)
	for dec.More() {
		var e ui.WatchEvent
		if err := dec.Decode(&e); err != nil {
			return nil, fmt.Errorf("parse the events of factory watch: %w", err)
		}
		row := event{Kind: e.Kind, Factory: e.Factory, From: e.From, Error: e.Error}
		if e.Task != nil {
			t := opTaskOf(e.Factory, *e.Task)
			row.Task = &t
		}
		events = append(events, row)
	}
	res := map[string]any{"events": events}
	if len(events) == 0 {
		res["note"] = fmt.Sprintf("nothing to report in %d minutes", minutes)
	}
	return res, nil
}
