package notifications

import (
	"fmt"
	"testing"
)

// A released key must leave the eviction order, or a stale entry evicts a later reservation of it.
func TestDedupReleaseThenReserveSurvivesStaleEviction(t *testing.T) {
	d := NewDedup()
	d.Reserve("k")
	d.Release("k")
	d.Reserve("k")
	for i := range maxDedupEntries - 1 {
		d.Reserve(fmt.Sprint("o", i))
	}
	d.Reserve("x1") // evicts k, the oldest live key
	d.Release("x1")
	if !d.Reserve("k") {
		t.Fatal("k was evicted, so it must reserve again")
	}
	d.Reserve("x2") // evicts o0, not the live k
	if d.Reserve("k") {
		t.Fatal("live reservation of k was evicted by a stale order entry")
	}
}

func TestDedupEmptyKeyAlwaysReserves(t *testing.T) {
	d := NewDedup()
	if !d.Reserve("") || !d.Reserve("") {
		t.Fatal("empty key must not dedupe")
	}
}
