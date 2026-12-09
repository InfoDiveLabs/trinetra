package pluginhost

import (
	"crypto/rand"
	"encoding/hex"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
)

// Ticket is what an admin's click is bound to.
type Ticket struct {
	Plugin                  string
	Perm                    plugin.Permission
	Verb, Target, User, Via string
}

// ActionDeps are the daemon facilities Actions reads on every call.
type ActionDeps struct {
	Scope func(id string) (plugin.Scope, bool)
	Deny  func() []string
	Own   func() Own
	Audit func(plugin.AuditEntry) error
	Emit  func(kind string, perm plugin.Permission, payload any)
	Now   func() time.Time
}

// Call describes one action a plugin asks the host to run; Match, when set, is what the grant and the deny list see instead of Target.
type Call struct {
	Plugin                   string
	Perm                     plugin.Permission
	Verb, Target, ID, Ticket string
	Kind                     TargetKind
	Labelled                 bool
	Event                    string
	Match                    string
}

type liveTicket struct {
	t  Ticket
	at time.Time
}

type auditWindow struct {
	start      time.Time
	n, dropped int
}

// Actions issues click tickets and gates every action behind them, the grant, the protected set and the limits.
type Actions struct {
	d          ActionDeps
	mu         sync.Mutex
	tickets    map[string]liveTicket
	calls      map[string][]time.Time
	unattended map[string][]time.Time
	inflight   map[string]int
	busy       map[string]bool
	windows    map[string]*auditWindow
}

// NewActions returns an Actions over d; it starts no goroutine.
func NewActions(d ActionDeps) *Actions {
	if d.Now == nil {
		d.Now = time.Now
	}
	return &Actions{d: d, tickets: map[string]liveTicket{}, calls: map[string][]time.Time{}, unattended: map[string][]time.Time{},
		inflight: map[string]int{}, busy: map[string]bool{}, windows: map[string]*auditWindow{}}
}

// Mint returns a single-use ticket for t, valid for plugin.TicketTTL.
func (a *Actions) Mint(t Ticket) (string, error) {
	if t.Plugin == "" || t.Perm == "" || t.Verb == "" || t.Target == "" {
		return "", fmt.Errorf("%w: incomplete ticket", plugin.ErrTicket)
	}
	var b [16]byte
	if _, err := rand.Read(b[:]); err != nil {
		return "", err
	}
	tok := hex.EncodeToString(b[:])
	now := a.d.Now()
	a.mu.Lock()
	defer a.mu.Unlock()
	live := 0
	for k, lt := range a.tickets {
		switch {
		case now.Sub(lt.at) > plugin.TicketTTL:
			delete(a.tickets, k)
		case lt.t.Plugin == t.Plugin:
			live++
		}
	}
	if live >= plugin.MaxLiveTickets {
		return "", fmt.Errorf("%w: too many unspent tickets for %s", plugin.ErrRateLimited, t.Plugin)
	}
	a.tickets[tok] = liveTicket{t, now}
	return tok, nil
}

// Forget drops id's tickets and counters.
func (a *Actions) Forget(id string) {
	a.DropTickets(id)
	a.mu.Lock()
	delete(a.calls, id)
	delete(a.inflight, id)
	delete(a.windows, id)
	for k := range a.unattended {
		if strings.HasPrefix(k, id+"\x00") {
			delete(a.unattended, k)
		}
	}
	a.mu.Unlock()
}

// DropTickets discards id's unspent tickets.
func (a *Actions) DropTickets(id string) {
	a.mu.Lock()
	for k, lt := range a.tickets {
		if lt.t.Plugin == id {
			delete(a.tickets, k)
		}
	}
	a.mu.Unlock()
}

// Run is an admitted action; End must be called once it finishes.
type Run struct {
	User string
	a    *Actions
	c    Call
	via  string
	at   time.Time
	busy string
	done bool
}

func (c Call) matchName() string {
	if c.Match != "" {
		return c.Match
	}
	return c.Target
}

func pruneTimes(ts []time.Time, now time.Time, window time.Duration) []time.Time {
	i := 0
	for i < len(ts) && now.Sub(ts[i]) >= window {
		i++
	}
	return ts[i:]
}

func denied(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{plugin.ErrPermissionDenied}, args...)...)
}

// Begin runs every check, writes the audit line and reserves the slots; nothing runs when it errors.
func (a *Actions) Begin(c Call) (*Run, error) {
	now := a.d.Now()
	user, via, err := a.admit(c, now)
	if err != nil {
		a.refused(c, user, via, err, now)
		return nil, err
	}
	r := &Run{User: user, a: a, c: c, via: via, at: now, busy: string(c.Kind) + "\x00" + c.Target}
	if err := a.audit(c, user, via, "allowed", now); err != nil {
		a.release(r)
		return nil, fmt.Errorf("the action was not run: the audit log could not be written: %w", err)
	}
	return r, nil
}

func (a *Actions) admit(c Call, now time.Time) (user, via string, err error) {
	user, via = "unknown", "plugin"
	if c.Ticket == "" {
		user = "unattended"
	}
	info := plugin.InfoOf(c.Perm)
	var sc plugin.Scope
	var ok bool
	if a.d.Scope != nil {
		sc, ok = a.d.Scope(c.Plugin)
	}
	granted, has := sc.Perms[c.Perm]
	if !ok || !has || info.Tier == 0 {
		return user, via, denied("%s is not granted to %s", c.Perm, c.Plugin)
	}
	if len(info.Verbs) > 0 && !granted.AllowsVerb(c.Verb) {
		return user, via, denied("%s %q is outside this plugin's grant", c.Perm, c.Verb)
	}
	a.mu.Lock()
	lt, found := a.tickets[c.Ticket]
	if c.Ticket != "" {
		delete(a.tickets, c.Ticket)
	}
	a.mu.Unlock()
	if c.Ticket != "" {
		if !found || now.Sub(lt.at) > plugin.TicketTTL || lt.t.Plugin != c.Plugin || lt.t.Perm != c.Perm || lt.t.Verb != c.Verb || lt.t.Target != c.Target {
			return user, via, fmt.Errorf("%w: expired, spent or issued for another action", plugin.ErrTicket)
		}
		user, via = lt.t.User, lt.t.Via
	} else if !granted.Unattended {
		return user, via, denied("%s needs an admin's click; this plugin was not granted unattended use", c.Perm)
	}
	name := c.matchName()
	if info.Targets != "" && !plugin.TargetMatch(granted.Targets, name, c.Labelled) {
		return user, via, denied("%s is not among the %s this plugin was granted", name, info.Targets)
	}
	var deny []string
	if a.d.Deny != nil {
		deny = a.d.Deny()
	}
	var own Own
	if a.d.Own != nil {
		own = a.d.Own()
	}
	if reason, ok := Protected(c.Kind, name, c.ID, own, deny); !ok {
		return user, via, denied("%s is protected: %s", name, reason)
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	ukey := c.Plugin + "\x00" + c.Target
	a.calls[c.Plugin] = pruneTimes(a.calls[c.Plugin], now, time.Minute)
	if c.Ticket == "" {
		a.unattended[ukey] = pruneTimes(a.unattended[ukey], now, time.Hour)
		if len(a.unattended[ukey]) >= plugin.UnattendedPerTargetHour {
			return user, via, fmt.Errorf("%w: unattended calls on %s are capped at %d an hour", plugin.ErrRateLimited, c.Target, plugin.UnattendedPerTargetHour)
		}
	}
	if len(a.calls[c.Plugin]) >= plugin.ActionsPerMinute {
		return user, via, fmt.Errorf("%w: at most %d actions a minute", plugin.ErrRateLimited, plugin.ActionsPerMinute)
	}
	bkey := string(c.Kind) + "\x00" + c.Target
	switch {
	case a.busy[bkey]:
		return user, via, fmt.Errorf("%w: already running on %s", plugin.ErrBusy, c.Target)
	case a.inflight[c.Plugin] >= plugin.MaxActionInflight:
		return user, via, fmt.Errorf("%w: at most %d actions at once", plugin.ErrBusy, plugin.MaxActionInflight)
	}
	a.calls[c.Plugin] = append(a.calls[c.Plugin], now)
	if c.Ticket == "" {
		a.unattended[ukey] = append(a.unattended[ukey], now)
	}
	a.busy[bkey] = true
	a.inflight[c.Plugin]++
	return user, via, nil
}

func (a *Actions) release(r *Run) {
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.done {
		return
	}
	r.done = true
	delete(a.busy, r.busy)
	if a.inflight[r.c.Plugin] > 0 {
		a.inflight[r.c.Plugin]--
	}
}

type eventPayload struct {
	Plugin string `json:"plugin"`
	Verb   string `json:"verb"`
	Target string `json:"target"`
	User   string `json:"user"`
}

// End releases the run's slots, audits the result and, on success, emits the run's event.
func (r *Run) End(err error) {
	r.a.release(r)
	res := "ok"
	if err != nil {
		res = "failed: " + err.Error()
	}
	now := r.a.d.Now()
	_ = r.a.audit(r.c, r.User, r.via, fmt.Sprintf("%s (%dms)", res, now.Sub(r.at).Milliseconds()), now)
	if perm := readPermOf(r.c.Perm); err == nil && r.c.Event != "" && perm != "" && r.a.d.Emit != nil {
		r.a.d.Emit(r.c.Event, perm, map[string]string{"plugin": r.c.Plugin, "verb": r.c.Verb, "target": r.c.Target, "user": r.User})
	}
}

func readPermOf(p plugin.Permission) plugin.Permission {
	switch {
	case strings.HasPrefix(string(p), "docker."):
		return plugin.PermDockerRead
	case p == plugin.PermSystemdControl:
		return plugin.PermSystemdRead
	case p == plugin.PermGuestsControl:
		return plugin.PermGuestsRead
	}
	return ""
}

func (a *Actions) audit(c Call, user, via, result string, now time.Time) error {
	if a.d.Audit == nil {
		return fmt.Errorf("no audit sink")
	}
	return a.d.Audit(plugin.AuditEntry{TS: now.Unix(), Actor: user, Via: via, Action: "plugin.action", Plugin: c.Plugin,
		Detail: fmt.Sprintf("%s %s %s: %s", c.Perm, c.Verb, c.Target, result)})
}

func (a *Actions) refused(c Call, user, via string, err error, now time.Time) {
	a.mu.Lock()
	w := a.windows[c.Plugin]
	if w == nil {
		w = &auditWindow{start: now}
		a.windows[c.Plugin] = w
	}
	var dropped int
	if now.Sub(w.start) >= time.Minute {
		dropped = w.dropped
		*w = auditWindow{start: now}
	}
	w.n++
	write := w.n <= plugin.RefusedAuditPerMinute
	if !write {
		w.dropped++
	}
	a.mu.Unlock()
	if dropped > 0 && a.d.Audit != nil {
		_ = a.d.Audit(plugin.AuditEntry{TS: now.Unix(), Actor: "daemon", Via: "plugin", Action: "plugin.action", Plugin: c.Plugin,
			Detail: fmt.Sprintf("suppressed %d refused calls in the last minute", dropped)})
	}
	if write {
		_ = a.audit(c, user, via, "refused: "+err.Error(), now)
	}
}
