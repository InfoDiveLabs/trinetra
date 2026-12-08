package main

import (
	"fmt"
	"sort"
	"strings"
	"sync"
)

// Hysteresis is how far below the threshold a GPU must cool before its alert resolves.
const Hysteresis = 5.0

// Op is an alert call the rules want made.
type Op struct {
	Resolve  bool
	Key      string
	Severity string
	Title    string
	Body     string
}

// Rules tracks which GPUs have an active hot alert.
type Rules struct {
	mu  sync.Mutex
	hot map[string]bool
}

// NewRules returns empty rule state.
func NewRules() *Rules { return &Rules{hot: map[string]bool{}} }

func hotKey(id string) string { return "gpu." + id + ".hot" }

func idOfKey(key string) string { return strings.TrimSuffix(strings.TrimPrefix(key, "gpu."), ".hot") }

// Observe raises at temp >= warn and resolves below warn-Hysteresis. A GPU that vanished resolves its alert.
func (r *Rules) Observe(gpus []GPU, warn float64) []Op {
	r.mu.Lock()
	defer r.mu.Unlock()
	var ops []Op
	seen := map[string]bool{}
	for _, g := range gpus {
		seen[g.ID] = true
		if g.TempC == nil {
			continue
		}
		t := *g.TempC
		switch {
		case !r.hot[g.ID] && t >= warn:
			r.hot[g.ID] = true
			ops = append(ops, Op{Key: hotKey(g.ID), Severity: "warning",
				Title: fmt.Sprintf("GPU %s is at %.0f C", g.ID, t),
				Body:  fmt.Sprintf("%s reads %.0f C (alert threshold %.0f C)", g.Name, t, warn)})
		case r.hot[g.ID] && t < warn-Hysteresis:
			delete(r.hot, g.ID)
			ops = append(ops, Op{Resolve: true, Key: hotKey(g.ID), Body: fmt.Sprintf("%s cooled to %.0f C", g.Name, t)})
		}
	}
	var gone []string
	for id := range r.hot {
		if !seen[id] {
			gone = append(gone, id)
		}
	}
	sort.Strings(gone)
	for _, id := range gone {
		delete(r.hot, id)
		ops = append(ops, Op{Resolve: true, Key: hotKey(id), Body: "GPU no longer found"})
	}
	return ops
}

// Revert undoes the state change behind an op whose host call failed, so the next poll retries it.
func (r *Rules) Revert(op Op) {
	r.mu.Lock()
	defer r.mu.Unlock()
	id := idOfKey(op.Key)
	if op.Resolve {
		r.hot[id] = true
	} else {
		delete(r.hot, id)
	}
}
