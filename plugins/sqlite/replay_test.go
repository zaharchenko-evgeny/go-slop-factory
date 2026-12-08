package sqlite

import (
	"context"
	"testing"

	"github.com/zaharchenko-evgeny/go-slop-factory/core"
)

// A journal from before stored decisions gains the table on open.
func TestJournalWithoutDecisionsTableIsMigrated(t *testing.T) {
	p := jpath(t)
	j := openJ(t, p)
	if _, err := j.db.Exec(`DROP TABLE decisions`); err != nil {
		t.Fatal(err)
	}
	j.Close()
	j = openJ(t, p)
	defer j.Close()
	if err := j.StoreDecision(context.Background(), "ev", "ev", []core.Effect{{Key: "k", Kind: "merge"}}); err != nil {
		t.Fatal(err)
	}
}
