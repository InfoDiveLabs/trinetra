package plugin

import (
	"context"
	"errors"
	"sync"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/safego"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const (
	// relayColumnRows is how many rows one relayed column request covers: one plugin's two columns of that many rows stay near 450 KB at the cell limits, well under the relay frame.
	relayColumnRows = 250
	maxRelayColumns = 4
	relayWorkers    = 4
	relayMaxRows    = 2000
	remoteFresh     = 15 * time.Second
	remoteUsable    = 5 * time.Minute
	remoteMaxKeys   = 64
	remoteColdTries = 3
	remoteFailLimit = 3
	remoteFailPause = 60 * time.Second
)

// relayActionsWait is how long a read waits for another node's row actions before answering without them.
var relayActionsWait = 2 * time.Second

type remoteKey struct {
	node, object string
	role         manifest.Role
}

type remoteEntry struct {
	cols     []RowColumn
	rows     map[string]bool
	at       time.Time
	inflight bool
	fails    int
	paused   time.Time
	cold     int
	used     uint64
}

// remoteRecheck is how long after a refresh that found no cells the master asks again, so the first view fills in about a second later.
var remoteRecheck = time.Second

// remoteCols caches what other nodes' plugins answered for a table, so that a page read never waits on a relay.
type remoteCols struct {
	now func() time.Time
	mu  sync.Mutex
	m   map[remoteKey]*remoteEntry
	n   uint64
	wg  sync.WaitGroup
}

func (c *remoteCols) clock() time.Time {
	if c.now != nil {
		return c.now()
	}
	return time.Now()
}

func (c *remoteCols) wait() { c.wg.Wait() }

// entry returns k's entry, dropping the least recently used one past remoteMaxKeys; c.mu is held.
func (c *remoteCols) entry(k remoteKey) *remoteEntry {
	if c.m == nil {
		c.m = map[remoteKey]*remoteEntry{}
	}
	c.n++
	e := c.m[k]
	if e == nil {
		if len(c.m) >= remoteMaxKeys {
			var oldest remoteKey
			var min uint64
			first := true
			for kk, ee := range c.m {
				if first || ee.used < min {
					oldest, min, first = kk, ee.used, false
				}
			}
			delete(c.m, oldest)
		}
		e = &remoteEntry{}
		c.m[k] = e
	}
	e.used = c.n
	return e
}

// remoteColumns returns the cached columns of r.Node's plugins for r.Rows and, when they are missing or stale, starts one background refresh; it never waits for the node.
func (m *composed) remoteColumns(r RowHooksRequest) []RowColumn {
	if m.fleet == nil {
		return nil
	}
	var keys []string
	seen := map[string]bool{}
	for _, row := range r.Rows {
		if protocol.ValidRowKey(row.Key) && !seen[row.Key] && len(keys) < relayMaxRows {
			seen[row.Key] = true
			keys = append(keys, row.Key)
		}
	}
	k := remoteKey{r.Node, r.Object, r.Role}
	c := &m.rc
	c.mu.Lock()
	now := c.clock()
	e := c.entry(k)
	need := e.at.IsZero() || now.Sub(e.at) >= remoteFresh
	for _, key := range keys {
		need = need || !e.rows[key]
	}
	start := need && !e.inflight && !now.Before(e.paused)
	if start {
		e.inflight = true
		c.wg.Add(1)
	}
	var out []RowColumn
	usable := !e.at.IsZero() && now.Sub(e.at) <= remoteUsable
	for _, col := range e.cols {
		cp := col
		cp.Cells = nil
		if usable {
			for _, key := range keys {
				if cell, ok := col.Cells[key]; ok {
					if cp.Cells == nil {
						cp.Cells = map[string]protocol.Cell{}
					}
					cp.Cells[key] = cell
				}
			}
		}
		cp.Failing = cp.Failing || e.fails >= remoteFailLimit
		out = append(out, cp)
	}
	c.mu.Unlock()
	if start {
		req := r
		safego.Once("plugins:relaycols", func(context.Context) { m.refreshRemote(k, e, req, keys) })
	}
	return out
}

func nodeLevel(err error) bool {
	return err != nil && !errors.Is(err, protocol.ErrUnavailable) && !errors.Is(err, protocol.ErrTooLarge)
}

type relayTask struct {
	plugin string
	rows   []protocol.RowRef
}

// refreshRemote asks the node which columns it offers, then for each plugin's cells in chunks, relayWorkers calls at a time; the first node-level failure stops the rest.
func (m *composed) refreshRemote(k remoteKey, e *remoteEntry, r RowHooksRequest, keys []string) {
	c := &m.rc
	defer c.wg.Done()
	ask := r
	ask.Part, ask.PluginID, ask.Rows = PartColumns, "", nil
	hdr, err := m.fleet.RelayRowHooks(ask)
	var cols []RowColumn
	nodeFailed := nodeLevel(err)
	if err == nil {
		cols = hdr.Columns
		if len(cols) > maxRelayColumns {
			cols = cols[:maxRelayColumns]
		}
	}
	refs := make(map[string]protocol.RowRef, len(keys))
	for _, row := range r.Rows {
		refs[row.Key] = row
	}
	var tasks []relayTask
	for _, id := range pluginIDs(cols) {
		for i := 0; i < len(keys); i += relayColumnRows {
			t := relayTask{plugin: id}
			for _, key := range keys[i:min(len(keys), i+relayColumnRows)] {
				t.rows = append(t.rows, refs[key])
			}
			tasks = append(tasks, t)
		}
	}
	var mu sync.Mutex
	failedPlugin := map[string]bool{}
	cells := map[string]map[string]protocol.Cell{}
	flags := map[string]bool{}
	next := 0
	var wg sync.WaitGroup
	startWorkers := !nodeFailed
	for w := 0; startWorkers && w < relayWorkers; w++ {
		wg.Add(1)
		safego.Once("plugins:relaycols", func(context.Context) {
			defer wg.Done()
			for {
				mu.Lock()
				if nodeFailed || next >= len(tasks) {
					mu.Unlock()
					return
				}
				t := tasks[next]
				next++
				skip := failedPlugin[t.plugin]
				mu.Unlock()
				if skip {
					continue
				}
				req := r
				req.Part, req.PluginID, req.Rows = PartColumns, t.plugin, t.rows
				res, err := m.fleet.RelayRowHooks(req)
				mu.Lock()
				switch {
				case errors.Is(err, protocol.ErrUnavailable):
					failedPlugin[t.plugin] = true
				case nodeLevel(err):
					nodeFailed = true
				case err != nil:
					failedPlugin[t.plugin], flags[t.plugin] = true, true
				default:
					for _, col := range res.Columns {
						id := col.PluginID + "\x00" + col.SlotID
						if cells[id] == nil {
							cells[id] = map[string]protocol.Cell{}
						}
						for key, cell := range col.Cells {
							cells[id][key] = cell
						}
						flags[id] = flags[id] || col.Failing
					}
				}
				mu.Unlock()
			}
		})
	}
	wg.Wait()

	c.mu.Lock()
	defer c.mu.Unlock()
	e.inflight = false
	if c.m[k] != e {
		return
	}
	now := c.clock()
	if nodeFailed {
		e.fails++
		if e.fails >= remoteFailLimit {
			e.paused = now.Add(remoteFailPause)
		}
		if len(e.cols) == 0 {
			e.cols = append(e.cols, cols...)
		}
		for i := range e.cols {
			e.cols[i].Failing = true
		}
		return
	}
	var out []RowColumn
	for _, h := range cols {
		if failedPlugin[h.PluginID] && !flags[h.PluginID] {
			continue
		}
		id := h.PluginID + "\x00" + h.SlotID
		h.Cells = cells[id]
		h.Failing = flags[id] || flags[h.PluginID]
		out = append(out, h)
	}
	e.cols, e.at, e.fails, e.paused = out, now, 0, time.Time{}
	e.rows = make(map[string]bool, len(keys))
	for _, key := range keys {
		e.rows[key] = true
	}
	empty := false
	for _, col := range out {
		empty = empty || len(keys) > 0 && len(col.Cells) == 0 && !col.Failing
	}
	if !empty {
		e.cold = 0
		return
	}
	if e.cold++; e.cold <= remoteColdTries {
		c.wg.Add(1)
		safego.Once("plugins:relaycols", func(ctx context.Context) {
			select {
			case <-time.After(remoteRecheck):
				m.recheckRemote(k, e, r, keys)
			case <-ctx.Done():
				c.wg.Done()
			}
		})
	}
}

// recheckRemote runs the refresh again once after a fill that found no cells, unless one is already running or the entry is gone.
func (m *composed) recheckRemote(k remoteKey, e *remoteEntry, r RowHooksRequest, keys []string) {
	c := &m.rc
	c.mu.Lock()
	if c.m[k] != e || e.inflight || c.clock().Before(e.paused) {
		c.mu.Unlock()
		c.wg.Done()
		return
	}
	e.inflight = true
	c.mu.Unlock()
	safego.Once("plugins:relaycols", func(context.Context) { m.refreshRemote(k, e, r, keys) })
}

func pluginIDs(cols []RowColumn) []string {
	var ids []string
	for _, c := range cols {
		seen := false
		for _, id := range ids {
			seen = seen || id == c.PluginID
		}
		if !seen {
			ids = append(ids, c.PluginID)
		}
	}
	return ids
}
