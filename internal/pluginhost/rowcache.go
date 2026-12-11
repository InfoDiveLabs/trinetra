package pluginhost

import (
	"errors"
	"sync"
	"time"

	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const (
	rowFresh     = 15 * time.Second
	rowUsable    = 5 * time.Minute
	rowMaxKeys   = 64
	rowFailLimit = 3
	rowFailPause = 60 * time.Second
	rowMaxCells  = 2000
)

type rowKey struct {
	plugin, slotID string
	slot           manifest.Slot
	node           string
	role           manifest.Role
}

type cachedCell struct {
	cell protocol.Cell
	has  bool
	at   time.Time
}

type rowEntry struct {
	cells    map[string]cachedCell
	stat     *protocol.StatWidget
	statAt   time.Time
	statSet  bool
	inflight bool
	fails    int
	paused   time.Time
	used     uint64
}

// rowCache holds plugin column cells and stat tiles by (plugin, slot, node, role); a page read only ever takes from it.
type rowCache struct {
	now  func() time.Time
	logf func(format string, args ...any)

	mu     sync.Mutex
	m      map[rowKey]*rowEntry
	tick   uint64
	gen    map[string]uint64
	logged map[string]bool
	wg     sync.WaitGroup
}

func newRowCache() *rowCache {
	return &rowCache{now: time.Now, m: map[rowKey]*rowEntry{}, gen: map[string]uint64{}, logged: map[string]bool{}}
}

func (c *rowCache) log(format string, args ...any) {
	if c.logf != nil {
		c.logf(format, args...)
	}
}

// logOnce logs a dropped-slot line once per id.
func (c *rowCache) logOnce(id, format string, args ...any) {
	c.mu.Lock()
	seen := c.logged[id]
	if !seen && len(c.logged) < 1024 {
		c.logged[id] = true
	}
	c.mu.Unlock()
	if !seen {
		c.log(format, args...)
	}
}

// entry returns k's entry, creating it and dropping the least recently used one past rowMaxKeys; c.mu is held.
func (c *rowCache) entry(k rowKey) *rowEntry {
	c.tick++
	e := c.m[k]
	if e == nil {
		if len(c.m) >= rowMaxKeys {
			var oldest rowKey
			var min uint64
			first := true
			for kk, ee := range c.m {
				if first || ee.used < min {
					oldest, min, first = kk, ee.used, false
				}
			}
			delete(c.m, oldest)
		}
		e = &rowEntry{cells: map[string]cachedCell{}}
		c.m[k] = e
	}
	e.used = c.tick
	return e
}

type rowLookup struct {
	cells   map[string]protocol.Cell
	failing bool
	start   bool
	gen     uint64
	e       *rowEntry
}

// cells returns the usable cached cells for keys; start says the caller must begin the one refresh for k.
func (c *rowCache) cells(k rowKey, keys []string) rowLookup {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	e := c.entry(k)
	out := rowLookup{failing: e.fails >= rowFailLimit, e: e, gen: c.gen[k.plugin]}
	need := false
	for _, key := range keys {
		cc, ok := e.cells[key]
		if !ok || now.Sub(cc.at) >= rowFresh {
			need = true
		}
		if ok && cc.has && now.Sub(cc.at) <= rowUsable {
			if out.cells == nil {
				out.cells = map[string]protocol.Cell{}
			}
			out.cells[key] = cc.cell
		}
	}
	if need && !e.inflight && !now.Before(e.paused) {
		e.inflight = true
		out.start = true
		c.wg.Add(1)
	}
	return out
}

// stat returns k's usable cached tile; start says the caller must begin the one refresh.
func (c *rowCache) stat(k rowKey) (tile *protocol.StatWidget, failing bool, start bool, gen uint64, e *rowEntry) {
	c.mu.Lock()
	defer c.mu.Unlock()
	now := c.now()
	e = c.entry(k)
	if e.statSet && now.Sub(e.statAt) <= rowUsable {
		tile = e.stat
	}
	need := !e.statSet || now.Sub(e.statAt) >= rowFresh
	if need && !e.inflight && !now.Before(e.paused) {
		e.inflight = true
		start = true
		c.wg.Add(1)
	}
	return tile, e.fails >= rowFailLimit, start, c.gen[k.plugin], e
}

// current reports whether e still is k's entry and no invalidation has happened since gen; c.mu is held.
func (c *rowCache) current(k rowKey, e *rowEntry, gen uint64) bool {
	return c.m[k] == e && c.gen[k.plugin] == gen
}

// refreshed ends a refresh that returned err: a busy plugin is not a failing one.
func (c *rowCache) refreshed(k rowKey, e *rowEntry, gen uint64, err error) {
	if errors.Is(err, protocol.ErrBusy) {
		c.mu.Lock()
		e.inflight = false
		c.mu.Unlock()
		c.wg.Done()
		return
	}
	c.failed(k, e, gen, err)
}

func (c *rowCache) failed(k rowKey, e *rowEntry, gen uint64, why error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	defer c.wg.Done()
	e.inflight = false
	if !c.current(k, e, gen) {
		return
	}
	e.fails++
	if e.fails >= rowFailLimit {
		e.paused = c.now().Add(rowFailPause)
		c.log("plugin %s %s: %d refreshes failed, pausing %v: %v", k.plugin, k.slotID, e.fails, rowFailPause, why)
	}
}

func (c *rowCache) storeCells(k rowKey, e *rowEntry, gen uint64, asked []string, got map[string]protocol.Cell) {
	c.mu.Lock()
	defer c.mu.Unlock()
	defer c.wg.Done()
	e.inflight = false
	if !c.current(k, e, gen) {
		return
	}
	now := c.now()
	e.fails, e.paused = 0, time.Time{}
	for _, key := range asked {
		cell, has := got[key]
		e.cells[key] = cachedCell{cell: cell, has: has, at: now}
	}
	if len(e.cells) > rowMaxCells {
		for key, cc := range e.cells {
			if now.Sub(cc.at) > rowUsable {
				delete(e.cells, key)
			}
		}
	}
	if len(e.cells) > rowMaxCells {
		keep := make(map[string]cachedCell, len(asked))
		for _, key := range asked {
			keep[key] = e.cells[key]
		}
		e.cells = keep
	}
}

func (c *rowCache) storeStat(k rowKey, e *rowEntry, gen uint64, w *protocol.StatWidget) {
	c.mu.Lock()
	defer c.mu.Unlock()
	defer c.wg.Done()
	e.inflight = false
	if !c.current(k, e, gen) {
		return
	}
	e.fails, e.paused = 0, time.Time{}
	e.stat, e.statAt, e.statSet = w, c.now(), true
}

// invalidate forgets everything held for plugin id and discards refreshes already running.
func (c *rowCache) invalidate(id string) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.gen[id]++
	for k := range c.m {
		if k.plugin == id {
			delete(c.m, k)
		}
	}
}

func (c *rowCache) wait() { c.wg.Wait() }
