package main

import (
	"fmt"
	"hash/fnv"
	"path"
	"sort"
	"strings"
	"sync"
	"time"
	"unicode/utf8"
)

const (
	maxLineBytes  = 2048
	keepRecent    = 5
	bodyLineRunes = 300
	maxKeyLen     = 96
)

// Op is an alert call the engine wants made.
type Op struct {
	Resolve  bool
	Key      string
	Severity string
	Title    string
	Body     string
}

func capLine(s string) string {
	if len(s) <= maxLineBytes {
		return s
	}
	n := maxLineBytes
	for n > 0 && !utf8.RuneStart(s[n]) {
		n--
	}
	return s[:n]
}

func splitLines(logs string) []string {
	var out []string
	for _, p := range strings.Split(logs, "\n") {
		p = strings.TrimSuffix(p, "\r")
		if p != "" {
			out = append(out, capLine(p))
		}
	}
	return out
}

func hashes(lines []string) []uint64 {
	out := make([]uint64, len(lines))
	for i, l := range lines {
		h := fnv.New64a()
		_, _ = h.Write([]byte(l))
		out[i] = h.Sum64()
	}
	return out
}

// newCount returns how many trailing lines of cur were not in prev. The logs carry no timestamps,
// so it finds the smallest shift where the tail of prev equals the head of cur; no overlap means
// the log restarted or scrolled past the whole window, and every line is new.
func newCount(prev, cur []uint64) int {
	for s := 0; s < len(prev); s++ {
		k := len(prev) - s
		if k > len(cur) {
			continue
		}
		same := true
		for i := 0; i < k; i++ {
			if prev[s+i] != cur[i] {
				same = false
				break
			}
		}
		if same {
			return len(cur) - k
		}
	}
	return len(cur)
}

type hitState struct {
	rule      string
	container string
	hits      []time.Time
	last      time.Time
	recent    []string
	active    bool
}

// Engine dedupes container log polls and tracks each rule's alert state per container.
type Engine struct {
	mu      sync.Mutex
	rules   []Rule
	quiet   time.Duration
	tails   map[string][]uint64
	st      map[string]*hitState
	matches map[string]int
	retry   map[string]Op
}

// NewEngine returns an engine with no rules.
func NewEngine() *Engine {
	return &Engine{quiet: 10 * time.Minute, tails: map[string][]uint64{}, st: map[string]*hitState{},
		matches: map[string]int{}, retry: map[string]Op{}}
}

func sanitizeKeyPart(s string) string {
	var b strings.Builder
	for _, r := range strings.ToLower(s) {
		switch {
		case r >= 'a' && r <= 'z', r >= '0' && r <= '9', r == '_', r == '.', r == '-':
			b.WriteRune(r)
		default:
			b.WriteByte('-')
		}
	}
	return b.String()
}

func alertKey(rule, container string) string {
	k := "rule." + rule + "."
	c := sanitizeKeyPart(container)
	if room := maxKeyLen - len(k); len(c) > room {
		c = c[:room]
	}
	return k + c
}

func findRule(rules []Rule, name string) (Rule, bool) {
	for _, r := range rules {
		if r.Name == name {
			return r, true
		}
	}
	return Rule{}, false
}

func resolveOp(s *hitState, why string) Op {
	return Op{Resolve: true, Key: alertKey(s.rule, s.container), Body: why}
}

// SetRules replaces the rules and quiet period, resolving alerts of rules that were removed or changed.
func (e *Engine) SetRules(rules []Rule, quiet time.Duration) []Op {
	e.mu.Lock()
	defer e.mu.Unlock()
	old := e.rules
	e.rules, e.quiet = rules, quiet
	var ops []Op
	for k, s := range e.st {
		nr, ok := findRule(rules, s.rule)
		was, _ := findRule(old, s.rule)
		if ok && nr.spec() == was.spec() {
			continue
		}
		if s.active {
			ops = append(ops, resolveOp(s, "rule "+s.rule+" was changed or removed"))
		}
		delete(e.st, k)
	}
	for n := range e.matches {
		if _, ok := findRule(rules, n); !ok {
			delete(e.matches, n)
		}
	}
	return ops
}

// Wants reports whether any rule's container glob matches name.
func (e *Engine) Wants(name string) bool {
	e.mu.Lock()
	defer e.mu.Unlock()
	for _, r := range e.rules {
		if ok, _ := path.Match(r.Container, name); ok {
			return true
		}
	}
	return false
}

// Observe folds one container's log snapshot into the rules. The first snapshot of a container
// is a baseline: lines already in the log are not matched.
func (e *Engine) Observe(container, logs string, now time.Time) []Op {
	lines := splitLines(logs)
	cur := hashes(lines)
	e.mu.Lock()
	defer e.mu.Unlock()
	prev, seen := e.tails[container]
	e.tails[container] = cur
	if !seen {
		return nil
	}
	fresh := lines[len(lines)-newCount(prev, cur):]
	var ops []Op
	for _, r := range e.rules {
		if ok, _ := path.Match(r.Container, container); !ok {
			continue
		}
		var matched []string
		for _, l := range fresh {
			if r.Re.MatchString(l) {
				matched = append(matched, l)
			}
		}
		e.matches[r.Name] += len(matched)
		if len(matched) == 0 {
			continue
		}
		key := alertKey(r.Name, container)
		delete(e.retry, key)
		s := e.st[key]
		if s == nil {
			s = &hitState{rule: r.Name, container: container}
			e.st[key] = s
		}
		s.hits = pruneHits(s.hits, now, r.Within)
		if len(s.hits) == 0 && !s.active {
			s.recent = nil
		}
		for range matched {
			s.hits = append(s.hits, now)
		}
		if len(s.hits) > r.Count {
			s.hits = s.hits[len(s.hits)-r.Count:]
		}
		s.last = now
		s.recent = append(s.recent, matched...)
		if len(s.recent) > keepRecent {
			s.recent = s.recent[len(s.recent)-keepRecent:]
		}
		if !s.active && len(s.hits) >= r.Count {
			s.active = true
			ops = append(ops, raiseOp(r, s))
		}
	}
	return ops
}

func pruneHits(h []time.Time, now time.Time, within time.Duration) []time.Time {
	i := 0
	for i < len(h) && now.Sub(h[i]) > within {
		i++
	}
	return h[i:]
}

func raiseOp(r Rule, s *hitState) Op {
	var b strings.Builder
	if r.Count > 1 {
		fmt.Fprintf(&b, "%d matches in %s within %s. Last lines:", r.Count, s.container, r.Within)
	} else {
		fmt.Fprintf(&b, "Match in %s. Last lines:", s.container)
	}
	for _, l := range s.recent {
		b.WriteString("\n")
		b.WriteString(clip(l, bodyLineRunes))
	}
	return Op{Key: alertKey(r.Name, s.container), Severity: r.Severity,
		Title: fmt.Sprintf("%s: pattern matched in %s", r.Name, s.container), Body: b.String()}
}

func clip(s string, n int) string {
	if utf8.RuneCountInString(s) <= n {
		return s
	}
	return string([]rune(s)[:n]) + "..."
}

// Tick resolves alerts with no match for the quiet period, retries failed resolves and drops stale counting state.
func (e *Engine) Tick(now time.Time) []Op {
	e.mu.Lock()
	defer e.mu.Unlock()
	var ops []Op
	for k, op := range e.retry {
		ops = append(ops, op)
		delete(e.retry, k)
	}
	for k, s := range e.st {
		r, ok := findRule(e.rules, s.rule)
		switch {
		case !ok:
			delete(e.st, k)
		case s.active && now.Sub(s.last) >= e.quiet:
			ops = append(ops, resolveOp(s, fmt.Sprintf("no matches for %s", e.quiet)))
			delete(e.st, k)
		case !s.active && now.Sub(s.last) > r.Within:
			delete(e.st, k)
		}
	}
	return ops
}

// Retain forgets every container not in keep and resolves their active alerts.
func (e *Engine) Retain(keep map[string]bool) []Op {
	e.mu.Lock()
	defer e.mu.Unlock()
	for c := range e.tails {
		if !keep[c] {
			delete(e.tails, c)
		}
	}
	var ops []Op
	for k, s := range e.st {
		if keep[s.container] {
			continue
		}
		if s.active {
			ops = append(ops, resolveOp(s, "container "+s.container+" is gone"))
		}
		delete(e.st, k)
	}
	return ops
}

// TakeMatches returns the matched-line count per rule since the last call, with every rule present.
func (e *Engine) TakeMatches() map[string]int {
	e.mu.Lock()
	defer e.mu.Unlock()
	out := make(map[string]int, len(e.rules))
	for _, r := range e.rules {
		out[r.Name] = e.matches[r.Name]
	}
	e.matches = map[string]int{}
	return out
}

// Revert undoes the state change behind an op whose host call failed: a failed raise is retried on
// the next match, a failed resolve on the next tick.
func (e *Engine) Revert(op Op) {
	e.mu.Lock()
	defer e.mu.Unlock()
	if op.Resolve {
		e.retry[op.Key] = op
		return
	}
	if s := e.st[op.Key]; s != nil {
		s.active = false
	}
}

// Active describes one firing alert for the page.
type Active struct {
	Rule, Container string
	Last            time.Time
}

// Actives lists firing alerts, ordered by rule then container.
func (e *Engine) Actives() []Active {
	e.mu.Lock()
	defer e.mu.Unlock()
	var out []Active
	for _, s := range e.st {
		if s.active {
			out = append(out, Active{Rule: s.rule, Container: s.container, Last: s.last})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Rule != out[j].Rule {
			return out[i].Rule < out[j].Rule
		}
		return out[i].Container < out[j].Container
	})
	return out
}
