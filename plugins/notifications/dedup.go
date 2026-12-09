package notifications

import (
	"slices"
	"sync"
)

// maxDedupEntries bounds how many sent keys a Dedup remembers; the oldest is evicted first.
const maxDedupEntries = 4096

// Dedup remembers recently reserved effect keys so one key is sent once. It is safe for concurrent use.
type Dedup struct {
	mu    sync.Mutex
	sent  map[string]bool
	order []string // reserved keys, oldest first; always the same set as sent
}

// NewDedup returns an empty Dedup.
func NewDedup() *Dedup { return &Dedup{sent: map[string]bool{}} }

// Reserve claims key and reports false when it is already held. An empty key always reserves.
func (d *Dedup) Reserve(key string) bool {
	if key == "" {
		return true
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.sent[key] {
		return false
	}
	for len(d.sent) >= maxDedupEntries && len(d.order) > 0 {
		delete(d.sent, d.order[0])
		d.order = d.order[1:]
	}
	if len(d.order) == 0 {
		d.order = nil
	} else if cap(d.order) > 2*maxDedupEntries && len(d.order) <= maxDedupEntries {
		d.order = slices.Clone(d.order)
	}
	d.sent[key] = true
	d.order = append(d.order, key)
	return true
}

// Release frees key so a later Reserve claims it again, e.g. after a failed send.
func (d *Dedup) Release(key string) {
	if key == "" {
		return
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if !d.sent[key] {
		return
	}
	delete(d.sent, key)
	i := slices.Index(d.order, key)
	d.order = slices.Delete(d.order, i, i+1)
}
