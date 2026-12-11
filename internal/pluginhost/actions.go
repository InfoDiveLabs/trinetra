package pluginhost

import (
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"strings"
	"sync"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

// Ticket is what an admin's click is bound to.
type Ticket struct {
	Plugin                  string
	Perm                    manifest.Permission
	Verb, Target, User, Via string
}

// ActionDeps are the daemon facilities Actions reads on every call.
type ActionDeps struct {
	Scope func(id string) (manifest.Scope, bool)
	Deny  func() []string
	Own   func() Own
	Audit func(plugin.AuditEntry) error
	Emit  func(kind string, perm manifest.Permission, payload any)
	Now   func() time.Time
}

// Call describes one action a plugin asks the host to run; Match, when set, is what the grant and the deny list see instead of Target. A HostWide call also holds the host, so no KindHost action runs beside it.
type Call struct {
	Plugin                   string
	Perm                     manifest.Permission
	Verb, Target, ID, Ticket string
	Kind                     TargetKind
	Labelled                 bool
	Event                    string
	Match                    string
	HostnamePath             string
	HostsPath                string
	ResolvConfPath           string
	NetworkMode              string
	PidMode                  string
	HostWide                 bool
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
	pre        map[string]*preBucket
}

type preBucket struct {
	tokens float64
	at     time.Time
}

// NewActions returns an Actions over d; it starts no goroutine.
func NewActions(d ActionDeps) *Actions {
	if d.Now == nil {
		d.Now = time.Now
	}
	return &Actions{d: d, tickets: map[string]liveTicket{}, calls: map[string][]time.Time{}, unattended: map[string][]time.Time{},
		inflight: map[string]int{}, busy: map[string]bool{}, windows: map[string]*auditWindow{}, pre: map[string]*preBucket{}}
}

// Mint returns a single-use ticket for t, valid for plugin.TicketTTL.
func (a *Actions) Mint(t Ticket) (string, error) {
	if t.Plugin == "" || t.Perm == "" || t.Verb == "" || t.Target == "" || t.User == "" {
		return "", fmt.Errorf("%w: incomplete ticket", protocol.ErrTicket)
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
		case now.Sub(lt.at) > protocol.TicketTTL:
			delete(a.tickets, k)
		case lt.t.Plugin == t.Plugin:
			live++
		}
	}
	if live >= protocol.MaxLiveTickets {
		return "", fmt.Errorf("%w: too many unspent tickets for %s", protocol.ErrRateLimited, t.Plugin)
	}
	a.tickets[tok] = liveTicket{t, now}
	return tok, nil
}

// Grant returns id's current scope and the clock Actions uses.
func (a *Actions) Grant(id string) (manifest.Scope, bool, time.Time) {
	var sc manifest.Scope
	var ok bool
	if a.d.Scope != nil {
		sc, ok = a.d.Scope(id)
	}
	return sc, ok, a.d.Now()
}

// Forget drops id's tickets and counters.
func (a *Actions) Forget(id string) {
	a.DropTickets(id)
	a.mu.Lock()
	delete(a.calls, id)
	delete(a.inflight, id)
	delete(a.pre, id+"\x00ticketed")
	delete(a.pre, id+"\x00unattended")
	var dropped int
	if w := a.windows[id]; w != nil {
		dropped = w.dropped
	}
	delete(a.windows, id)
	for k := range a.unattended {
		if strings.HasPrefix(k, id+"\x00") {
			delete(a.unattended, k)
		}
	}
	a.mu.Unlock()
	a.flushSuppressed(id, dropped, a.d.Now())
}

func (a *Actions) flushSuppressed(id string, n int, now time.Time) {
	if n > 0 && a.d.Audit != nil {
		_ = a.d.Audit(plugin.AuditEntry{TS: now.Unix(), Actor: "daemon", Via: "plugin", Action: "plugin.action", Plugin: id,
			Detail: fmt.Sprintf("suppressed %d refused calls", n)})
	}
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
	busy []string
	done bool
}

func (c Call) busyKeys() []string {
	keys := []string{string(c.Kind) + "\x00" + c.Target}
	if c.HostWide && c.Kind != KindHost {
		keys = append(keys, string(KindHost)+"\x00host")
	}
	return keys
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

const maxFieldLen = 200

func validField(f string, backslash bool) bool {
	for _, r := range f {
		if !(r >= 'a' && r <= 'z' || r >= 'A' && r <= 'Z' || r >= '0' && r <= '9' || strings.ContainsRune("_.@:+/-", r) || backslash && r == '\\') {
			return false
		}
	}
	return true
}

func validKind(k TargetKind) bool {
	switch k {
	case KindContainer, KindProject, KindUnit, KindProcess, KindGuest, KindFolder, KindHost:
		return true
	}
	return false
}

func show(s string) string {
	if len(s) <= maxFieldLen && validField(s, false) {
		return s
	}
	return fmt.Sprintf("%.40q", s)
}

func denied(format string, args ...any) error {
	return fmt.Errorf("%w: "+format, append([]any{protocol.ErrPermissionDenied}, args...)...)
}

// Begin runs every check, writes the audit line and reserves the slots; nothing runs when it errors.
func (a *Actions) Begin(c Call) (*Run, error) {
	now := a.d.Now()
	user, via, err := a.admit(c, now)
	if err != nil {
		a.refused(c, user, via, err, now)
		return nil, err
	}
	r := &Run{User: user, a: a, c: c, via: via, at: now, busy: c.busyKeys()}
	if err := a.audit(c, user, via, "allowed", now); err != nil {
		a.release(r)
		return nil, fmt.Errorf("the action was not run: the audit log could not be written: %w", err)
	}
	return r, nil
}

// Precheck refuses, without spending a ticket, taking a slot or counting a call, what Begin would refuse on the grant, the ticket, the targets as an upper bound, the deny list or the unattended caps; Begin stays the authority. A call it admits takes a token from the plugin's pre-Begin bucket for ticketed or unattended calls; each refills ActionsPerMinute a minute.
func (a *Actions) Precheck(c Call) error {
	now := a.d.Now()
	user, via, err := a.precheck(c, now)
	if err == nil && !a.takePre(c.Plugin, c.Ticket != "", now) {
		err = fmt.Errorf("%w: at most %d actions a minute", protocol.ErrRateLimited, protocol.ActionsPerMinute)
	}
	if err != nil {
		a.refused(c, user, via, err, now)
	}
	return err
}

func (a *Actions) takePre(id string, ticketed bool, now time.Time) bool {
	const capacity = float64(protocol.ActionsPerMinute)
	key := id + "\x00unattended"
	if ticketed {
		key = id + "\x00ticketed"
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	b := a.pre[key]
	if b == nil {
		b = &preBucket{tokens: capacity, at: now}
		a.pre[key] = b
	}
	if d := now.Sub(b.at); d > 0 {
		b.tokens = min(capacity, b.tokens+d.Minutes()*capacity)
	}
	b.at = now
	if b.tokens < 1 {
		return false
	}
	b.tokens--
	return true
}

func targetRefusal(c Call, name string, targets string) error {
	switch c.Kind {
	case KindContainer:
		return denied("%s is not a container this plugin may control", show(name))
	case KindProject:
		return denied("%s is not a Compose project this plugin may update", show(name))
	}
	return denied("%s is not among the %s this plugin was granted", name, targets)
}

func (a *Actions) precheck(c Call, now time.Time) (user, via string, err error) {
	user, via = "unknown", "plugin"
	if c.Ticket == "" {
		user = "unattended"
	}
	info := manifest.InfoOf(c.Perm)
	var sc manifest.Scope
	var ok bool
	if a.d.Scope != nil {
		sc, ok = a.d.Scope(c.Plugin)
	}
	granted, has := sc.Perms[c.Perm]
	if !ok || !has || info.Tier == 0 {
		return user, via, denied("%s is not granted to %s", show(string(c.Perm)), c.Plugin)
	}
	if len(info.Verbs) > 0 && !granted.AllowsVerb(c.Verb) {
		return user, via, denied("%s %q is outside this plugin's grant", c.Perm, c.Verb)
	}
	a.mu.Lock()
	lt, found := a.tickets[c.Ticket]
	minute := len(pruneTimes(a.calls[c.Plugin], now, time.Minute))
	hour := len(pruneTimes(a.unattended[c.Plugin+"\x00"+c.Target], now, time.Hour))
	a.mu.Unlock()
	if c.Ticket != "" {
		if !found || now.Sub(lt.at) > protocol.TicketTTL || lt.t.Plugin != c.Plugin || lt.t.Perm != c.Perm || lt.t.Verb != c.Verb || lt.t.Target != c.Target {
			return user, via, fmt.Errorf("%w: expired, spent or issued for another action", protocol.ErrTicket)
		}
		user, via = lt.t.User, lt.t.Via
		if via == "" {
			via = "plugin"
		}
	} else if !granted.Unattended || info.Mode != manifest.ModeInteractiveOrUnattended {
		return user, via, denied("%s needs an admin's click; this plugin was not granted unattended use", c.Perm)
	}
	name := c.matchName()
	if info.Targets != "" && !manifest.TargetMatch(granted.Targets, name, true) {
		return user, via, targetRefusal(c, name, info.Targets)
	}
	kind := c.Kind
	if kind == KindContainer {
		kind = ""
	}
	for _, n := range []string{name, c.Target} {
		if reason, ok := a.protect(kind, n, ContainerFacts{}); !ok {
			return user, via, denied("%s is protected: %s", n, reason)
		}
	}
	if c.Ticket == "" && hour >= protocol.UnattendedPerTargetHour {
		return user, via, fmt.Errorf("%w: unattended calls on %s are capped at %d an hour", protocol.ErrRateLimited, c.Target, protocol.UnattendedPerTargetHour)
	}
	if c.Ticket == "" && minute >= protocol.ActionsPerMinute {
		return user, via, fmt.Errorf("%w: at most %d actions a minute", protocol.ErrRateLimited, protocol.ActionsPerMinute)
	}
	return user, via, nil
}

func (a *Actions) admit(c Call, now time.Time) (user, via string, err error) {
	user, via = "unknown", "plugin"
	if c.Ticket == "" {
		user = "unattended"
	}
	a.mu.Lock()
	lt, found := a.tickets[c.Ticket]
	if c.Ticket != "" {
		delete(a.tickets, c.Ticket)
	}
	a.mu.Unlock()
	for i, f := range []string{string(c.Perm), c.Verb, c.Target, c.Match, c.ID} {
		esc := c.Kind == KindUnit && (i == 2 || i == 3)
		if len(f) > maxFieldLen || (f != "" && !validField(f, esc)) {
			return user, via, denied("a call field is empty, too long or has characters a name cannot have")
		}
	}
	if c.Perm == "" || c.Verb == "" || c.Target == "" || !validKind(c.Kind) {
		return user, via, denied("the call lacks a permission, verb, target or known target kind")
	}
	info := manifest.InfoOf(c.Perm)
	var sc manifest.Scope
	var ok bool
	if a.d.Scope != nil {
		sc, ok = a.d.Scope(c.Plugin)
	}
	granted, has := sc.Perms[c.Perm]
	if !ok || !has || info.Tier == 0 {
		return user, via, denied("%s is not granted to %s", show(string(c.Perm)), c.Plugin)
	}
	if len(info.Verbs) > 0 && !granted.AllowsVerb(c.Verb) {
		return user, via, denied("%s %q is outside this plugin's grant", c.Perm, c.Verb)
	}
	if c.Ticket != "" {
		if !found || now.Sub(lt.at) > protocol.TicketTTL || lt.t.Plugin != c.Plugin || lt.t.Perm != c.Perm || lt.t.Verb != c.Verb || lt.t.Target != c.Target {
			return user, via, fmt.Errorf("%w: expired, spent or issued for another action", protocol.ErrTicket)
		}
		user, via = lt.t.User, lt.t.Via
		if via == "" {
			via = "plugin"
		}
	} else if !granted.Unattended || info.Mode != manifest.ModeInteractiveOrUnattended {
		return user, via, denied("%s needs an admin's click; this plugin was not granted unattended use", c.Perm)
	}
	name := c.matchName()
	if info.Targets != "" && !manifest.TargetMatch(granted.Targets, name, c.Labelled) {
		return user, via, targetRefusal(c, name, info.Targets)
	}
	for _, n := range []string{name, c.Target} {
		if reason, ok := a.protect(c.Kind, n, ContainerFacts{ID: c.ID, HostnamePath: c.HostnamePath, HostsPath: c.HostsPath, ResolvConfPath: c.ResolvConfPath, NetworkMode: c.NetworkMode, PidMode: c.PidMode}); !ok {
			return user, via, denied("%s is protected: %s", n, reason)
		}
	}
	a.mu.Lock()
	defer a.mu.Unlock()
	ukey := c.Plugin + "\x00" + c.Target
	if cs := pruneTimes(a.calls[c.Plugin], now, time.Minute); len(cs) == 0 {
		delete(a.calls, c.Plugin)
	} else {
		a.calls[c.Plugin] = cs
	}
	recent := pruneTimes(a.unattended[ukey], now, time.Hour)
	if c.Ticket == "" && len(recent) >= protocol.UnattendedPerTargetHour {
		return user, via, fmt.Errorf("%w: unattended calls on %s are capped at %d an hour", protocol.ErrRateLimited, c.Target, protocol.UnattendedPerTargetHour)
	}
	if len(a.calls[c.Plugin]) >= protocol.ActionsPerMinute {
		return user, via, fmt.Errorf("%w: at most %d actions a minute", protocol.ErrRateLimited, protocol.ActionsPerMinute)
	}
	keys := c.busyKeys()
	for _, k := range keys {
		if a.busy[k] {
			_, t, _ := strings.Cut(k, "\x00")
			return user, via, fmt.Errorf("%w: already running on %s", protocol.ErrBusy, t)
		}
	}
	if a.inflight[c.Plugin] >= protocol.MaxActionInflight {
		return user, via, fmt.Errorf("%w: at most %d actions at once", protocol.ErrBusy, protocol.MaxActionInflight)
	}
	a.calls[c.Plugin] = append(a.calls[c.Plugin], now)
	if c.Ticket == "" {
		for k, ts := range a.unattended {
			if ts = pruneTimes(ts, now, time.Hour); len(ts) == 0 {
				delete(a.unattended, k)
			} else {
				a.unattended[k] = ts
			}
		}
		a.unattended[ukey] = append(a.unattended[ukey], now)
	}
	for _, k := range keys {
		a.busy[k] = true
	}
	a.inflight[c.Plugin]++
	return user, via, nil
}

// Refused audits a refusal a broker reached after Precheck admitted c.
func (a *Actions) Refused(c Call, err error) {
	now := a.d.Now()
	user, via, _ := a.precheck(c, now)
	a.refused(c, user, via, err, now)
}

func (a *Actions) denied(name string) bool {
	return a.d.Deny != nil && globAny(a.d.Deny(), name) != ""
}

func (a *Actions) protect(kind TargetKind, name string, f ContainerFacts) (string, bool) {
	var deny []string
	if a.d.Deny != nil {
		deny = a.d.Deny()
	}
	var own Own
	if a.d.Own != nil {
		own = a.d.Own()
	}
	return Protected(kind, name, f, own, deny)
}

func (a *Actions) release(r *Run) bool {
	a.mu.Lock()
	defer a.mu.Unlock()
	if r.done {
		return false
	}
	r.done = true
	for _, k := range r.busy {
		delete(a.busy, k)
	}
	if a.inflight[r.c.Plugin] > 0 {
		a.inflight[r.c.Plugin]--
	}
	return true
}

// End releases the run's slots, audits the result and, on success, emits the run's event.
func (r *Run) End(err error) {
	if !r.a.release(r) {
		return
	}
	res := "ok"
	if err != nil {
		res = "failed: " + err.Error()
	}
	now := r.a.d.Now()
	if aerr := r.a.audit(r.c, r.User, r.via, fmt.Sprintf("%s (%dms)", res, now.Sub(r.at).Milliseconds()), now); aerr != nil {
		errlog.For("plugins").Errorf("plugins: result line for %s not audited: %v", r.c.Plugin, aerr)
	}
	if perm := readPermOf(r.c.Perm); err == nil && r.c.Event != "" && perm != "" && r.a.d.Emit != nil {
		r.a.d.Emit(r.c.Event, perm, map[string]string{"plugin": r.c.Plugin, "verb": r.c.Verb, "target": r.c.Target, "user": r.User})
	}
}

// Do runs fn and ends the run with its error; when fn panics the run ends as panicked and the panic continues.
func (r *Run) Do(fn func() error) (err error) {
	ok := false
	defer func() {
		if !ok {
			r.End(errors.New("panicked"))
		}
	}()
	err = fn()
	ok = true
	r.End(err)
	return err
}

func readPermOf(p manifest.Permission) manifest.Permission {
	switch {
	case strings.HasPrefix(string(p), "docker."):
		return manifest.PermDockerRead
	case p == manifest.PermSystemdControl:
		return manifest.PermSystemdRead
	case p == manifest.PermGuestsControl:
		return manifest.PermGuestsRead
	}
	return ""
}

func (a *Actions) audit(c Call, user, via, result string, now time.Time) error {
	if a.d.Audit == nil {
		return fmt.Errorf("no audit sink")
	}
	return a.d.Audit(plugin.AuditEntry{TS: now.Unix(), Actor: user, Via: via, Action: "plugin.action", Plugin: c.Plugin,
		Detail: fmt.Sprintf("%s %s %s: %s", show(string(c.Perm)), show(c.Verb), show(c.Target), result)})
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
	write := w.n <= protocol.RefusedAuditPerMinute
	notice := w.n == protocol.RefusedAuditPerMinute+1
	if !write {
		w.dropped++
	}
	a.mu.Unlock()
	a.flushSuppressed(c.Plugin, dropped, now)
	if notice && a.d.Audit != nil {
		_ = a.d.Audit(plugin.AuditEntry{TS: now.Unix(), Actor: "daemon", Via: "plugin", Action: "plugin.action", Plugin: c.Plugin,
			Detail: "further refusals are suppressed this minute"})
	}
	if write {
		_ = a.audit(c, user, via, "refused: "+err.Error(), now)
	}
}
