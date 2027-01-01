package github

import (
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"sort"
	"strings"
	"sync"
	"time"

	"github.com/zaharchenko-evgeny/go-slop-factory/plugins/vcs"
)

const (
	defaultCacheTTL     = 15 * time.Second
	defaultCacheEntries = 2048 // a task takes about 10 entries, and an entry pushed out is a request that counts
	maxCacheEntryBytes  = 4 << 20
	maxETagBytes        = 32 << 20
)

type etagEntry struct {
	ETag     string          `json:"etag"`
	Body     json.RawMessage `json:"body"`
	LastUsed time.Time       `json:"last_used"`
}

type snapshotEntry struct {
	Facts     *vcs.PRFacts `json:"facts"`
	ExpiresAt time.Time    `json:"expires_at"`
}

// cache stores conditional-request validators and short-lived PR snapshots.
// The directory is shared by every process that uses the same GitHub host and token,
// so a fresh `factory overview` process reuses the daemon's validators.
type cache struct {
	dir        string
	maxEntries int
	ttl        time.Duration

	mu        sync.Mutex
	etags     map[string]*etagEntry
	etagBytes int
}

func newCache(dir string, maxEntries int, ttl time.Duration) *cache {
	if maxEntries <= 0 {
		maxEntries = defaultCacheEntries
	}
	return &cache{dir: dir, maxEntries: maxEntries, ttl: ttl,
		etags: map[string]*etagEntry{}}
}

func (c *cache) etagPath(key string) string     { return filepath.Join(c.dir, hashKey(key)+".etag.json") }
func (c *cache) snapshotPath(key string) string { return filepath.Join(c.dir, hashKey(key)+".pr.json") }

// getETag returns the cached validator and body for a GET URL.
func (c *cache) getETag(key string) (*etagEntry, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if e, ok := c.etags[key]; ok {
		e.LastUsed = time.Now()
		return e, true
	}
	if c.dir == "" {
		return nil, false
	}
	e := readJSON[etagEntry](c.etagPath(key))
	if e == nil || e.ETag == "" || len(e.Body) > maxCacheEntryBytes {
		return nil, false
	}
	e.LastUsed = time.Now()
	c.etags[key] = e
	c.etagBytes += len(e.Body)
	c.evictETagsLocked()
	return e, true
}

// putETag stores a successful GET response when the host sent a validator.
func (c *cache) putETag(key, etag string, body []byte) {
	if etag == "" || len(body) > maxCacheEntryBytes {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if old := c.etags[key]; old != nil {
		c.etagBytes -= len(old.Body)
	}
	e := &etagEntry{ETag: etag, Body: append(json.RawMessage(nil), body...), LastUsed: time.Now()}
	c.etags[key] = e
	c.etagBytes += len(e.Body)
	c.evictETagsLocked()
	c.writeEntry(c.etagPath(key), e)
	c.pruneLocked(".etag.json")
}

// getSnapshot returns a fresh PR snapshot. ok is true for a cached "no PR" result too.
// Snapshots live on disk only, so a write in one process invalidates them for every process.
func (c *cache) getSnapshot(key string) (*vcs.PRFacts, bool) {
	if c.ttl <= 0 || c.dir == "" {
		return nil, false
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	e := readJSON[snapshotEntry](c.snapshotPath(key))
	if e == nil {
		return nil, false
	}
	if time.Now().After(e.ExpiresAt) {
		c.remove(c.snapshotPath(key))
		return nil, false
	}
	return clonePRFacts(e.Facts), true
}

// putSnapshot caches a ReadPR result, including a nil result (no PR yet).
func (c *cache) putSnapshot(key string, facts *vcs.PRFacts) {
	if c.ttl <= 0 || c.dir == "" {
		return
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	now := time.Now()
	e := &snapshotEntry{Facts: clonePRFacts(facts), ExpiresAt: now.Add(c.ttl)}
	c.writeEntry(c.snapshotPath(key), e)
	c.pruneLocked(".pr.json")
}

// invalidateSnapshots drops every PR snapshot. A write or merge makes them stale.
// It does not clear validators: the next GET still validates with GitHub for free.
func (c *cache) invalidateSnapshots() {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.dir == "" {
		return
	}
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		return
	}
	for _, de := range entries {
		if strings.HasSuffix(de.Name(), ".pr.json") {
			c.remove(filepath.Join(c.dir, de.Name()))
		}
	}
}

func (c *cache) evictETagsLocked() {
	for len(c.etags) > c.maxEntries || c.etagBytes > maxETagBytes {
		key := c.oldestETagLocked()
		if key == "" {
			return
		}
		c.etagBytes -= len(c.etags[key].Body)
		delete(c.etags, key)
	}
}

func (c *cache) oldestETagLocked() string {
	key := ""
	var when time.Time
	for k, v := range c.etags {
		if key == "" || v.LastUsed.Before(when) {
			key, when = k, v.LastUsed
		}
	}
	return key
}

// pruneLocked bounds the directory so a long-lived daemon cannot grow it forever.
func (c *cache) pruneLocked(suffix string) {
	if c.dir == "" {
		return
	}
	entries, err := os.ReadDir(c.dir)
	if err != nil {
		return
	}
	var files []string
	for _, de := range entries {
		if strings.HasSuffix(de.Name(), suffix) {
			files = append(files, de.Name())
		}
	}
	if len(files) <= c.maxEntries {
		return
	}
	sort.Slice(files, func(i, j int) bool {
		return c.modTime(files[i]).Before(c.modTime(files[j]))
	})
	for _, name := range files[:len(files)-c.maxEntries] {
		c.remove(filepath.Join(c.dir, name))
	}
}

func (c *cache) modTime(name string) time.Time {
	st, err := os.Stat(filepath.Join(c.dir, name))
	if err != nil {
		return time.Time{}
	}
	return st.ModTime()
}

func (c *cache) writeEntry(path string, v any) {
	if c.dir == "" {
		return
	}
	data, err := json.Marshal(v)
	if err != nil {
		return
	}
	if err := os.MkdirAll(c.dir, 0o755); err != nil {
		return
	}
	tmp, err := os.CreateTemp(c.dir, "cache-*.tmp")
	if err != nil {
		return
	}
	name := tmp.Name()
	if _, err := tmp.Write(data); err != nil {
		tmp.Close()
		c.remove(name)
		return
	}
	if err := tmp.Close(); err != nil {
		c.remove(name)
		return
	}
	if err := os.Rename(name, path); err != nil {
		c.remove(name)
	}
}

func (c *cache) remove(path string) { _ = os.Remove(path) }

func readJSON[T any](path string) *T {
	data, err := os.ReadFile(path)
	if err != nil {
		return nil
	}
	var out T
	if err := json.Unmarshal(data, &out); err != nil {
		return nil
	}
	return &out
}

func hashKey(key string) string {
	sum := sha256.Sum256([]byte(key))
	return hex.EncodeToString(sum[:16])
}

func clonePRFacts(p *vcs.PRFacts) *vcs.PRFacts {
	if p == nil {
		return nil
	}
	cp := *p
	cp.Reviews = append([]vcs.Review(nil), p.Reviews...)
	cp.ReviewersAtHead = append([]string(nil), p.ReviewersAtHead...)
	cp.ApproversAtHead = append([]string(nil), p.ApproversAtHead...)
	cp.ChangesRequestedByAtHead = append([]string(nil), p.ChangesRequestedByAtHead...)
	return &cp
}
