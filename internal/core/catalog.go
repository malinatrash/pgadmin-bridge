package core

import (
	"encoding/json/v2"
	"errors"
	"fmt"
	"sync"
	"time"

	"github.com/malinatrash/pgadmin-bridge/v2/internal/port"
)

const (
	maxCachedRows  = 5000
	maxEntries     = 500
	validateEvery  = 5 * time.Second
	unvalidatedTTL = time.Minute
	catalogFile    = "catalog.json"
)

// table is a result held in memory.
type table struct {
	Columns  []port.Column `json:"columns"`
	IsRowset bool          `json:"rowset"`
	Rows     []port.Row    `json:"rows"`
	Status   string        `json:"status"`
}

type cacheKey struct {
	Scope port.Scope `json:"scope"`
	Sets  string     `json:"sets"`
	SQL   string     `json:"sql"`
}

type entry struct {
	Key      cacheKey  `json:"key"`
	Table    table     `json:"table"`
	Mark     string    `json:"mark"`
	StoredAt time.Time `json:"stored_at"`
	UsedAt   time.Time `json:"used_at"`
}

// snapshot is what the bridge knows about the schema of one database.
type snapshot struct {
	Scope         port.Scope `json:"scope"`
	Mark          string     `json:"mark"`
	Since         int64      `json:"since"`
	CheckedXid    int64      `json:"checked_xid"`
	CheckedAt     time.Time  `json:"checked_at"`
	IsUnsupported bool       `json:"unsupported"`
}

// pattern is an incremental catalog query with its row limit by age left out.
type pattern struct {
	SQL       string        `json:"sql"`
	Columns   []port.Column `json:"columns"`
	Confirmed int           `json:"confirmed"`
	Uses      int           `json:"uses"`
	IsRefuted bool          `json:"refuted"`
}

type flight struct {
	done  chan struct{}
	table table
	err   error
}

type stored struct {
	Entries   []*entry    `json:"entries"`
	Snapshots []*snapshot `json:"snapshots"`
	Patterns  []*pattern  `json:"patterns"`
}

// catalog remembers answers to catalog queries and proves they are still true.
type catalog struct {
	mu        sync.Mutex
	entries   map[cacheKey]*entry
	flights   map[cacheKey]*flight
	snapshots map[port.Scope]*snapshot
	patterns  map[string]*pattern
	hits      uint64
	misses    uint64
	isDirty   bool
}

func newCatalog() *catalog {
	return &catalog{
		entries:   map[cacheKey]*entry{},
		flights:   map[cacheKey]*flight{},
		snapshots: map[port.Scope]*snapshot{},
		patterns:  map[string]*pattern{},
	}
}

// do returns the cached answer for key or runs fetch once for everyone asking at the same time.
func (c *catalog) do(key cacheKey, mark string, maxAge time.Duration, fetch func() (table, error)) (table, error) {
	c.mu.Lock()

	if hit, ok := c.fresh(key, mark, maxAge); ok {
		c.mu.Unlock()

		return hit, nil
	}

	running, isFollower := c.flights[key]
	if !isFollower {
		running = &flight{done: make(chan struct{})}
		c.flights[key] = running
	}

	c.mu.Unlock()

	if isFollower {
		return c.follow(running, fetch)
	}

	answer, err := fetch()
	c.land(key, running, answer, mark, err)

	return answer, err
}

func (c *catalog) fresh(key cacheKey, mark string, maxAge time.Duration) (table, bool) {
	hit, ok := c.entries[key]
	if !ok {
		return table{}, false
	}

	if mark == "" {
		maxAge = min(maxAge, unvalidatedTTL)
	}

	now := time.Now()
	if hit.Mark != mark || now.Sub(hit.StoredAt) > maxAge {
		delete(c.entries, key)

		return table{}, false
	}

	hit.UsedAt = now
	c.hits++

	return hit.Table, true
}

func (c *catalog) follow(running *flight, fetch func() (table, error)) (table, error) {
	<-running.done

	if running.err != nil {
		return fetch()
	}

	c.mu.Lock()
	c.hits++
	c.mu.Unlock()

	return running.table, nil
}

func (c *catalog) land(key cacheKey, running *flight, answer table, mark string, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()

	delete(c.flights, key)

	running.table, running.err = answer, err
	close(running.done)

	if err != nil {
		return
	}

	c.misses++

	if len(answer.Rows) > maxCachedRows {
		return
	}

	now := time.Now()
	c.entries[key] = &entry{Key: key, Table: answer, Mark: mark, StoredAt: now, UsedAt: now}
	c.isDirty = true
	c.evict()
}

func (c *catalog) evict() {
	for len(c.entries) > maxEntries {
		var oldest *entry

		for _, e := range c.entries {
			if oldest == nil || e.UsedAt.Before(oldest.UsedAt) {
				oldest = e
			}
		}

		delete(c.entries, oldest.Key)
	}
}

// view returns what is known about the schema of a database.
func (c *catalog) view(scope port.Scope) snapshot {
	c.mu.Lock()
	defer c.mu.Unlock()

	if known, ok := c.snapshots[scope]; ok {
		return *known
	}

	return snapshot{Scope: scope}
}

// observe records the schema mark read at transaction id xid.
func (c *catalog) observe(scope port.Scope, mark string, xid int64) {
	c.mu.Lock()
	defer c.mu.Unlock()

	known, ok := c.snapshots[scope]
	if !ok || known.Mark != mark {
		known = &snapshot{Scope: scope, Mark: mark, Since: xid}
		c.snapshots[scope] = known
	}

	known.CheckedXid, known.CheckedAt = xid, time.Now()
	c.isDirty = true
}

// expire makes the next reader check the schema again.
func (c *catalog) expire(scope port.Scope) {
	c.mu.Lock()
	defer c.mu.Unlock()

	if known, ok := c.snapshots[scope]; ok {
		known.CheckedAt = time.Time{}
	}
}

// disable stops checking the schema of a database that cannot be fingerprinted.
func (c *catalog) disable(scope port.Scope) {
	c.mu.Lock()
	defer c.mu.Unlock()

	c.snapshots[scope] = &snapshot{Scope: scope, IsUnsupported: true}
}

// recall returns what is known about an incremental query.
func (c *catalog) recall(sql string) (pattern, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	known, ok := c.patterns[sql]
	if !ok {
		return pattern{}, false
	}

	return *known, true
}

// learn records whether an incremental query came back empty when nothing had changed.
func (c *catalog) learn(sql string, columns []port.Column, isEmpty bool) {
	c.mu.Lock()
	defer c.mu.Unlock()

	known, ok := c.patterns[sql]
	if !ok {
		known = &pattern{SQL: sql}
		c.patterns[sql] = known
	}

	known.Columns = columns
	c.isDirty = true

	if isEmpty {
		known.Confirmed++

		return
	}

	known.IsRefuted = true
}

// use counts one more incremental query that could be answered without pgAdmin.
func (c *catalog) use(sql string) int {
	c.mu.Lock()
	defer c.mu.Unlock()

	known, ok := c.patterns[sql]
	if !ok {
		return 0
	}

	known.Uses++

	return known.Uses
}

func (c *catalog) counters() (entries int, hits, misses uint64) {
	c.mu.Lock()
	defer c.mu.Unlock()

	return len(c.entries), c.hits, c.misses
}

// load restores what an earlier run saved.
func (c *catalog) load(storage port.Storage) error {
	data, err := storage.Read(catalogFile)
	if errors.Is(err, port.ErrNotFound) {
		return nil
	}

	if err != nil {
		return fmt.Errorf("reading the catalog cache: %w", err)
	}

	var saved stored
	if err := json.Unmarshal(data, &saved); err != nil {
		return fmt.Errorf("decoding the catalog cache: %w", err)
	}

	c.mu.Lock()
	defer c.mu.Unlock()

	for _, e := range saved.Entries {
		c.entries[e.Key] = e
	}

	for _, s := range saved.Snapshots {
		c.snapshots[s.Scope] = s
	}

	for _, p := range saved.Patterns {
		c.patterns[p.SQL] = p
	}

	return nil
}

// save writes the cache down when it changed since the last save.
func (c *catalog) save(storage port.Storage) error {
	c.mu.Lock()

	if !c.isDirty {
		c.mu.Unlock()

		return nil
	}

	saved := stored{Entries: []*entry{}, Snapshots: []*snapshot{}, Patterns: []*pattern{}}
	for _, e := range c.entries {
		saved.Entries = append(saved.Entries, e)
	}

	for _, s := range c.snapshots {
		saved.Snapshots = append(saved.Snapshots, s)
	}

	for _, p := range c.patterns {
		saved.Patterns = append(saved.Patterns, p)
	}

	data, err := json.Marshal(saved)
	c.isDirty = false
	c.mu.Unlock()

	if err != nil {
		return fmt.Errorf("encoding the catalog cache: %w", err)
	}

	if err := storage.Write(catalogFile, data); err != nil {
		return fmt.Errorf("saving the catalog cache: %w", err)
	}

	return nil
}
