// Command trinetra-plugin-uptime is the Trinetra uptime plugin: HTTP, TCP, TLS-expiry, DNS, domain-expiry, SMTP and IMAP checks.
package main

import (
	"context"
	_ "embed"
	"encoding/json"
	"fmt"
	"log"
	"net/url"
	"os"
	"os/signal"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk"
)

//go:embed plugin.json
var manifestJSON []byte

const (
	maxChecks         = 100
	defaultInterval   = 60 * time.Second
	defaultTimeout    = 10 * time.Second
	defaultDownRuns   = 3
	defaultCertDays   = 14
	defaultDomainDays = 30
)

type app struct {
	p      *pluginsdk.Plugin
	prober *Prober
	store  *Store
	rules  *Rules
	sched  *Scheduler

	now       func() time.Time
	locMu     sync.Mutex
	locations *Locations
	sloMu     sync.Mutex
	sloKick   chan struct{}

	mu             sync.Mutex
	downAfter      int
	certWarnDays   int
	domainWarnDays int
	warnedReject   bool
	running        int
	notRun         int
	lineErrs       []string
	unrecorded     map[string]bool
	slo            sloPlan
}

func newApp(prober *Prober) *app {
	a := &app{
		p: pluginsdk.New(pluginsdk.Options{Manifest: manifestJSON}), prober: prober,
		store: NewStore(), rules: NewRules(), now: time.Now, locations: NewLocations(), sloKick: make(chan struct{}, 1), slo: sloPlan{entries: map[string]*sloEntry{}}, downAfter: defaultDownRuns, certWarnDays: defaultCertDays, domainWarnDays: defaultDomainDays,
	}
	a.sched = NewScheduler(prober.Run, a.onResult)
	a.p.OnConfig(a.apply)
	a.p.HandleValidateConfig(validateConfig)
	a.p.HandleSlot("checks", func(ctx context.Context, req pluginsdk.SlotRequest) ([]pluginsdk.Widget, error) {
		cs, res := a.store.Snapshot()
		out := append(ChecksPage(cs, res, a.notes()), Objectives(cs, a.sloSnapshot())...)
		nodes, cells := a.locations.snapshot(a.now())
		return append(out, LocationTables(cs, nodes, cells)...), nil
	})
	a.p.Serve("checks@1", "list", func(ctx context.Context, callerID string, req json.RawMessage) (any, error) {
		return a.listChecks(), nil
	})
	a.p.HandleSlot("overview", func(ctx context.Context, req pluginsdk.SlotRequest) ([]pluginsdk.Widget, error) {
		cs, res := a.store.Snapshot()
		return Overview(cs, res), nil
	})
	return a
}

type checkInfo struct {
	Name   string `json:"name"`
	Kind   string `json:"kind"`
	Target string `json:"target"`
}

const maxListTarget = 512

// publicTarget drops credentials, query and fragment from a URL target and bounds its length.
func publicTarget(t string) string {
	if strings.Contains(t, "://") {
		if u, err := url.Parse(t); err == nil {
			u.User, u.RawQuery, u.ForceQuery, u.Fragment, u.RawFragment = nil, "", false, "", ""
			t = u.String()
		}
	}
	if r := []rune(t); len(r) > maxListTarget {
		t = string(r[:maxListTarget])
	}
	return t
}

func (a *app) listChecks() map[string]any {
	cs, _ := a.store.Snapshot()
	out := make([]checkInfo, 0, len(cs))
	for _, c := range cs {
		out = append(out, checkInfo{Name: c.Name, Kind: string(c.Kind), Target: publicTarget(c.Target)})
	}
	return map[string]any{"checks": out}
}

type parsed struct {
	checks []Check
	errs   []string
}

func parseLines(lines []string) parsed {
	var out parsed
	seen := map[string]int{}
	for i, line := range lines {
		if strings.TrimSpace(line) == "" {
			continue
		}
		c, err := ParseCheck(line)
		if err != nil {
			out.errs = append(out.errs, fmt.Sprintf("line %d %v", i+1, err))
			continue
		}
		if first, dup := seen[c.Name]; dup {
			out.errs = append(out.errs, fmt.Sprintf("line %d: name %q already used on line %d", i+1, c.Name, first))
			continue
		}
		seen[c.Name] = i + 1
		out.checks = append(out.checks, c)
	}
	return out
}

func joinErrs(errs []string) string {
	const show = 3
	if len(errs) <= show {
		return strings.Join(errs, "; ")
	}
	return fmt.Sprintf("%s; and %d more", strings.Join(errs[:show], "; "), len(errs)-show)
}

func validateConfig(cfg pluginsdk.Config) pluginsdk.FieldErrors {
	lines := cfg.Strings("checks")
	errs := parseLines(lines).errs
	if len(lines) > maxChecks {
		errs = append(errs, fmt.Sprintf("at most %d checks", maxChecks))
	}
	if len(errs) == 0 {
		return nil
	}
	return pluginsdk.FieldErrors{"checks": joinErrs(errs)}
}

func orDefault(d, def time.Duration) time.Duration {
	if d <= 0 {
		return def
	}
	return d
}

func (a *app) apply(cfg pluginsdk.Config) {
	p := parseLines(cfg.Strings("checks"))
	notRun := 0
	if len(p.checks) > maxChecks {
		notRun = len(p.checks) - maxChecks
		p.checks = p.checks[:maxChecks]
	}
	a.mu.Lock()
	a.running, a.notRun, a.lineErrs, a.unrecorded = len(p.checks), notRun, p.errs, map[string]bool{}
	a.planSLO(p.checks)
	a.downAfter = int(cfg.Int("down_after_runs"))
	if a.downAfter < 1 {
		a.downAfter = defaultDownRuns
	}
	a.certWarnDays = int(cfg.Int("cert_warn_days"))
	if a.certWarnDays < 1 {
		a.certWarnDays = defaultCertDays
	}
	a.domainWarnDays = int(cfg.Int("domain_warn_days"))
	if a.domainWarnDays < 1 {
		a.domainWarnDays = defaultDomainDays
	}
	a.mu.Unlock()

	a.sched.Stop()
	live := map[string]bool{}
	for _, c := range p.checks {
		live[c.Name] = true
	}
	a.sloMu.Lock()
	for _, name := range a.rules.Names() {
		if !live[name] {
			a.send(a.rules.Forget(name))
		}
	}
	for _, c := range p.checks {
		if c.SLO == 0 {
			a.send(a.rules.DropSLO(c.Name))
		}
	}
	a.store.SetChecks(p.checks)
	a.sloMu.Unlock()
	a.sched.Apply(p.checks, orDefault(cfg.Duration("default_interval"), defaultInterval), orDefault(cfg.Duration("default_timeout"), defaultTimeout))

	a.reportStatus()
	select {
	case a.sloKick <- struct{}{}:
	default:
	}
}

func seriesNames(c Check) []string {
	switch c.Kind {
	case KindTLS:
		return []string{"check." + c.Name + ".up", "cert." + c.Name + ".days_left"}
	case KindDomain:
		return []string{"check." + c.Name + ".up", "domain." + c.Name + ".days_left"}
	}
	return []string{"check." + c.Name + ".up", "check." + c.Name + ".latency_ms"}
}

// seriesFor returns what a result publishes: up always, plus latency (success), certificate days left (tls) or registration days left (domain).
func seriesFor(c Check, r Result) map[string]float64 {
	names := seriesNames(c)
	m := map[string]float64{names[0]: 0}
	if r.OK {
		m[names[0]] = 1
	}
	switch {
	case c.Kind == KindTLS && r.HasCert:
		m[names[1]] = r.CertDays
	case c.Kind == KindDomain:
		if r.HasDomain {
			m[names[1]] = r.DomainDays
		}
	case c.Kind != KindTLS && r.OK:
		m[names[1]] = float64(r.Latency.Microseconds()) / 1000
	}
	return m
}

func (a *app) onResult(c Check, r Result) {
	a.store.Record(c, r)
	a.publish(c, seriesFor(c, r))
	a.mu.Lock()
	down, cert, dom := a.downAfter, a.certWarnDays, a.domainWarnDays
	a.mu.Unlock()
	a.send(a.rules.Observe(c, r, down, cert, dom))
}

func (a *app) publish(c Check, m map[string]float64) {
	resp, err := a.p.Publish(0, m)
	if err != nil {
		a.p.Logf("warn", "publish %s: %v", c.Name, err)
		return
	}
	rejected := false
	for _, n := range resp.Rejected {
		for _, own := range seriesNames(c) {
			rejected = rejected || n == own
		}
	}
	a.mu.Lock()
	changed := a.unrecorded[c.Name] != rejected
	if rejected {
		a.unrecorded[c.Name] = true
	} else {
		delete(a.unrecorded, c.Name)
	}
	first := rejected && !a.warnedReject
	a.warnedReject = a.warnedReject || rejected
	a.mu.Unlock()
	if first {
		a.p.Logf("warn", "host rejected series %s", strings.Join(resp.Rejected, ", "))
	}
	if changed {
		a.reportStatus()
	}
}

func (a *app) summary() (state, msg string, notes []string, unrecorded map[string]bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	state, msg = "ok", fmt.Sprintf("%d checks running", a.running)
	unrecorded = make(map[string]bool, len(a.unrecorded))
	var names []string
	for n := range a.unrecorded {
		unrecorded[n] = true
		names = append(names, n)
	}
	sort.Strings(names)
	if a.notRun > 0 {
		notes = append(notes, fmt.Sprintf("%d checks not run: only the first %d checks are used (limit of %d).", a.notRun, maxChecks, maxChecks))
	}
	if len(names) > 0 {
		list := names
		more := ""
		if len(list) > 5 {
			more = fmt.Sprintf(" and %d more", len(list)-5)
			list = list[:5]
		}
		notes = append(notes, fmt.Sprintf("%d checks not recorded: the host's series limit for this plugin is reached, so their results are shown here but not stored or graphed (%s%s).", len(names), strings.Join(list, ", "), more))
	}
	if a.slo.skipped > 0 {
		notes = append(notes, fmt.Sprintf("%d objectives have no budget series: the checks' own series use the plugin's series limit (%d). Their alerts and the Objectives table still work.", a.slo.skipped, maxSeries))
	}
	var failed []string
	for n, e := range a.slo.entries {
		if e.Err != "" {
			failed = append(failed, n)
		}
	}
	sort.Strings(failed)
	if len(notes) > 0 || len(a.lineErrs) > 0 || len(failed) > 0 {
		state = "degraded"
		parts := append([]string(nil), notes...)
		if len(failed) > 0 {
			parts = append(parts, "objective series read failed for "+strings.Join(failed, ", ")+".")
		}
		if len(a.lineErrs) > 0 {
			parts = append(parts, joinErrs(a.lineErrs))
		}
		msg += "; " + strings.Join(parts, " ")
	}
	return state, msg, notes, unrecorded
}

func (a *app) reportStatus() {
	state, msg, _, _ := a.summary()
	_ = a.p.ReportStatus(state, msg)
}

func (a *app) notes() *Notes {
	_, _, lines, unrecorded := a.summary()
	return &Notes{Lines: lines, Unrecorded: unrecorded}
}

func (a *app) send(ops []Op) {
	for _, op := range ops {
		var err error
		if op.Resolve {
			err = a.p.ResolveAlert(op.Key, op.Body)
		} else {
			err = a.p.RaiseAlert(op.Key, op.Severity, op.Title, op.Body)
		}
		if err != nil {
			a.rules.Revert(op)
			a.p.Logf("warn", "alert %s: %v", op.Key, err)
		}
	}
}

func (a *app) run(ctx context.Context) error {
	defer a.sched.Stop()
	go a.locationLoop(ctx)
	go a.sloLoop(ctx)
	return a.p.Run(ctx)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := newApp(&Prober{}).run(ctx); err != nil {
		log.Fatal(err)
	}
}
