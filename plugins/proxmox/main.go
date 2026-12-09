// Command trinetra-plugin-proxmox is the Trinetra Proxmox plugin: Proxmox VE and optional Proxmox Backup Server.
package main

import (
	"context"
	_ "embed"
	"fmt"
	"log"
	"os"
	"os/signal"
	"regexp"
	"sort"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/InfoDiveLabs/trinetra/sdk/pluginsdk"
)

//go:embed plugin.json
var manifestJSON []byte

const (
	defaultInterval = 30 * time.Second
	defaultTimeout  = 15 * time.Second
	defaultFullPct  = 90
)

var (
	tokenIDPattern = regexp.MustCompile(`^[^@!\s]+@[^@!\s]+![^\s!]+$`)
	vmidPattern    = regexp.MustCompile(`^[0-9]{1,12}$`)
)

type settings struct {
	pveURL, tokenID, secret, ca string
	verify                      bool
	pbsURL, pbsID, pbsSecret    string
	interval, maxAge            time.Duration
	watch                       map[string]bool
	fullPct                     float64
}

func readSettings(cfg pluginsdk.Config) settings {
	s := settings{
		pveURL: strings.TrimSpace(cfg.String("url")), tokenID: strings.TrimSpace(cfg.String("token_id")), secret: cfg.String("token_secret"),
		ca: cfg.String("ca_pem"), verify: true,
		pbsURL: strings.TrimSpace(cfg.String("pbs_url")), pbsID: strings.TrimSpace(cfg.String("pbs_token_id")), pbsSecret: cfg.String("pbs_token_secret"),
		interval: cfg.Duration("interval"), maxAge: cfg.Duration("backup_max_age"), fullPct: float64(cfg.Int("storage_full_pct")),
		watch: map[string]bool{},
	}
	if _, set := cfg.Values["verify_tls"]; set {
		s.verify = cfg.Bool("verify_tls")
	}
	if s.interval <= 0 {
		s.interval = defaultInterval
	}
	if s.maxAge <= 0 {
		s.maxAge = defaultMaxAge
	}
	if s.fullPct <= 0 {
		s.fullPct = defaultFullPct
	}
	for _, w := range cfg.Strings("watch") {
		if w = strings.TrimSpace(w); w != "" {
			s.watch[w] = true
		}
	}
	return s
}

func validateConfig(cfg pluginsdk.Config) pluginsdk.FieldErrors {
	s := readSettings(cfg)
	errs := pluginsdk.FieldErrors{}
	group := func(urlKey, idKey, secKey, u, id, sec string) {
		if u == "" && id == "" && sec == "" {
			return
		}
		if u == "" {
			errs[urlKey] = urlKey + " is required when a token is set"
		} else if _, err := parseBase(u); err != nil {
			errs[urlKey] = err.Error()
		}
		if id == "" {
			errs[idKey] = idKey + " is required when " + urlKey + " is set"
		} else if !tokenIDPattern.MatchString(id) {
			errs[idKey] = idKey + " must look like user@realm!name"
		}
		if sec == "" {
			errs[secKey] = secKey + " is required when " + urlKey + " is set"
		}
	}
	group("url", "token_id", "token_secret", s.pveURL, s.tokenID, s.secret)
	group("pbs_url", "pbs_token_id", "pbs_token_secret", s.pbsURL, s.pbsID, s.pbsSecret)
	if strings.TrimSpace(s.ca) != "" {
		if _, err := tlsConfig(true, s.ca); err != nil {
			errs["ca_pem"] = err.Error()
		}
	}
	for _, w := range cfg.Strings("watch") {
		if w = strings.TrimSpace(w); w != "" && !vmidPattern.MatchString(w) {
			errs["watch"] = fmt.Sprintf("watch entries must be numeric vmids, got %q", w)
			break
		}
	}
	if len(errs) == 0 {
		return nil
	}
	return errs
}

type app struct {
	p       *pluginsdk.Plugin
	now     func() time.Time
	timeout time.Duration

	mu         sync.Mutex
	v          *view
	cancel     context.CancelFunc
	done       chan struct{}
	lastStatus string

	// below are touched only by the poll goroutine, or by apply after stop
	eng        *engine
	sel        selector
	last       *Data
	lastPicked []Guest
	lastLim    limits
	warned     map[string]bool
	logged     string
}

func newApp() *app {
	a := &app{p: pluginsdk.New(pluginsdk.Options{Manifest: manifestJSON}), now: time.Now, timeout: defaultTimeout, eng: newEngine(), warned: map[string]bool{}}
	a.p.OnConfig(a.apply)
	a.p.HandleValidateConfig(validateConfig)
	a.p.HandleSlot("cluster", func(ctx context.Context, req pluginsdk.SlotRequest) ([]pluginsdk.Widget, error) {
		return clusterPage(a.view()), nil
	})
	a.p.HandleSlot("overview", func(ctx context.Context, req pluginsdk.SlotRequest) ([]pluginsdk.Widget, error) {
		return overviewPanel(a.view()), nil
	})
	return a
}

func (a *app) view() *view {
	a.mu.Lock()
	defer a.mu.Unlock()
	return a.v
}

func (a *app) setView(v *view) {
	a.mu.Lock()
	a.v = v
	a.mu.Unlock()
}

func (a *app) stop() {
	a.mu.Lock()
	cancel, done := a.cancel, a.done
	a.cancel, a.done = nil, nil
	a.mu.Unlock()
	if cancel != nil {
		cancel()
		<-done
	}
}

func (a *app) status(state, msg string) {
	a.mu.Lock()
	same := a.lastStatus == state+"|"+msg
	a.lastStatus = state + "|" + msg
	a.mu.Unlock()
	if !same {
		_ = a.p.ReportStatus(state, msg)
	}
}

type runtime struct {
	s        settings
	pve, pbs *apiClient
}

func (a *app) apply(cfg pluginsdk.Config) {
	a.stop()
	s := readSettings(cfg)
	if errs := validateConfig(cfg); len(errs) > 0 {
		var msgs []string
		for _, k := range sortedKeys(errs) {
			msgs = append(msgs, errs[k])
		}
		a.setView(&view{Data: &Data{}, Problems: msgs})
		a.status("degraded", "invalid settings: "+strings.Join(msgs, "; "))
		return
	}
	rt := &runtime{s: s}
	tc, _ := tlsConfig(s.verify, s.ca)
	var err error
	if s.pveURL != "" {
		if rt.pve, err = newClient(s.pveURL, "PVEAPIToken="+s.tokenID+"="+s.secret, tc, a.timeout); err != nil {
			a.status("degraded", "invalid settings: "+err.Error())
			return
		}
	}
	if s.pbsURL != "" {
		if rt.pbs, err = newClient(s.pbsURL, "PBSAPIToken="+s.pbsID+":"+s.pbsSecret, tc, a.timeout); err != nil {
			a.status("degraded", "invalid settings: "+err.Error())
			return
		}
	}
	a.sel, a.last, a.lastPicked, a.lastLim = selector{}, nil, nil, limits{}
	empty := &Data{PVE: PVEData{Configured: rt.pve != nil}, PBS: PBSData{Configured: rt.pbs != nil}}
	a.setView(&view{Data: empty, MaxAge: s.maxAge})
	if rt.pve == nil && rt.pbs == nil {
		a.send(a.eng.evaluate(empty, a.opts(s)))
		a.status("degraded", "not configured: set the Proxmox VE url, token id and token secret")
		return
	}
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan struct{})
	a.mu.Lock()
	a.cancel, a.done = cancel, done
	a.mu.Unlock()
	go func() {
		defer close(done)
		defer func() {
			if rt.pve != nil {
				rt.pve.close()
			}
			if rt.pbs != nil {
				rt.pbs.close()
			}
		}()
		a.poll(ctx, rt)
		t := time.NewTicker(s.interval)
		defer t.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-t.C:
				a.poll(ctx, rt)
			}
		}
	}()
}

func sortedKeys(m map[string]string) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func (a *app) opts(s settings) alertOpts {
	return alertOpts{watch: s.watch, fullPct: s.fullPct, maxAge: s.maxAge, now: a.now()}
}

type namedErr struct {
	name string
	err  error
}

func collapse(prefix string, parts []namedErr) []string {
	var failed []namedErr
	for _, p := range parts {
		if p.err != nil {
			failed = append(failed, p)
		}
	}
	if len(failed) == 0 {
		return nil
	}
	first := describeErr(failed[0].err)
	same := len(failed) == len(parts)
	for _, f := range failed[1:] {
		same = same && describeErr(f.err) == first
	}
	if same {
		return []string{prefix + ": " + first}
	}
	out := make([]string, 0, len(failed))
	for _, f := range failed {
		out = append(out, prefix+" "+f.name+": "+describeErr(f.err))
	}
	return out
}

func problemsOf(d *Data) []string {
	var out []string
	if d.PVE.Configured {
		out = append(out, collapse("PVE", []namedErr{{"guests", d.PVE.GuestsErr}, {"nodes", d.PVE.NodesErr}, {"storage", d.PVE.StorageErr}})...)
	}
	if d.PBS.Configured {
		out = append(out, collapse("PBS", []namedErr{{"datastores", d.PBS.DSErr}, {"snapshots", d.PBS.SnapErr}, {"tasks", d.PBS.TaskErr}})...)
		out = append(out, d.PBS.NSNotes...)
	}
	return out
}

func plural(n int, word string) string {
	if n == 1 {
		return fmt.Sprintf("1 %s", word)
	}
	return fmt.Sprintf("%d %ss", n, word)
}

func (a *app) poll(ctx context.Context, rt *runtime) {
	pctx, cancel := context.WithTimeout(ctx, 6*a.timeout)
	defer cancel()
	now := a.now()
	cur := &Data{At: now}
	var wg sync.WaitGroup
	if rt.pve != nil {
		wg.Add(1)
		go func() { defer wg.Done(); cur.PVE = fetchPVE(pctx, rt.pve) }()
	}
	if rt.pbs != nil {
		wg.Add(1)
		go func() { defer wg.Done(); cur.PBS = fetchPBS(pctx, rt.pbs, now, rt.s.maxAge) }()
	}
	wg.Wait()
	if ctx.Err() != nil {
		return
	}
	if prev := a.last; prev != nil {
		keepStale(cur, prev)
	}
	a.last = cur

	problems := problemsOf(cur)
	pub := PVEData{}
	if cur.PVE.NodesErr == nil {
		pub.Nodes = cur.PVE.Nodes
	}
	if cur.PVE.StorageErr == nil {
		pub.Storage = cur.PVE.Storage
	}
	picked, lim := a.lastPicked, a.lastLim
	var pubPicked []Guest
	if cur.PVE.Configured && cur.PVE.GuestsErr == nil {
		picked, lim = a.sel.pick(cur.PVE.Guests, rt.s.watch)
		a.lastPicked, pubPicked = picked, picked
	}
	series, lim := buildSeries(&pub, pubPicked, lim)
	a.lastLim = lim
	if len(series) > 0 {
		if resp, err := a.p.Publish(0, series); err != nil {
			problems = append(problems, "could not publish series: "+err.Error())
		} else if n := len(resp.Rejected); n > 0 {
			problems = append(problems, fmt.Sprintf("%d series not recorded: the host's series limit for this plugin is reached", n))
		}
	}
	if failed := a.send(a.eng.evaluate(cur, a.opts(rt.s))); failed > 0 {
		problems = append(problems, fmt.Sprintf("%d alert updates failed, see the plugin log", failed))
	}

	a.setView(&view{Data: cur, Picked: picked, Lim: lim, Problems: problems, Now: now, MaxAge: rt.s.maxAge})
	a.report(cur, lim, problems)
}

func keepStale(cur, prev *Data) {
	if cur.PVE.GuestsErr != nil {
		cur.PVE.Guests = prev.PVE.Guests
	}
	if cur.PVE.NodesErr != nil {
		cur.PVE.Nodes = prev.PVE.Nodes
	}
	if cur.PVE.StorageErr != nil {
		cur.PVE.Storage = prev.PVE.Storage
	}
	if cur.PBS.DSErr != nil {
		cur.PBS.Datastores = prev.PBS.Datastores
	}
	if cur.PBS.DSErr != nil || cur.PBS.SnapErr != nil {
		cur.PBS.Snaps = prev.PBS.Snaps
	} else {
		for _, ds := range cur.PBS.Datastores {
			if !ds.Unavailable {
				continue
			}
			for _, s := range prev.PBS.Snaps {
				if s.Store == ds.Name {
					cur.PBS.Snaps = append(cur.PBS.Snaps, s)
				}
			}
		}
	}
	if cur.PBS.TaskErr != nil {
		cur.PBS.Tasks = prev.PBS.Tasks
	}
}

func (a *app) report(d *Data, lim limits, problems []string) {
	if len(problems) > 0 {
		msg := strings.Join(problems, "; ")
		if msg != a.logged {
			a.logged = msg
			a.p.Logf("warn", "%s", msg)
		}
		a.status("degraded", msg)
		return
	}
	a.logged = ""
	var parts []string
	if d.PVE.Configured {
		s := fmt.Sprintf("PVE: %s, %s", plural(len(d.PVE.Nodes), "node"), plural(len(d.PVE.Guests), "guest"))
		if lim.GuestsShown < lim.GuestsTotal {
			s += fmt.Sprintf(" (graphs cover %d of %d guests)", lim.GuestsShown, lim.GuestsTotal)
		}
		parts = append(parts, s)
	}
	if d.PBS.Configured {
		parts = append(parts, "PBS: "+plural(len(d.PBS.Datastores), "datastore"))
	}
	a.status("ok", strings.Join(parts, "; "))
}

// send makes the alert calls and returns how many failed.
func (a *app) send(ops []Op) int {
	failed := 0
	for _, op := range ops {
		var err error
		if op.Resolve {
			err = a.p.ResolveAlert(op.Key, op.Body)
		} else {
			err = a.p.RaiseAlert(op.Key, op.Severity, op.Title, op.Body)
		}
		if err != nil {
			failed++
			a.eng.revert(op)
			if !a.warned[op.Key] {
				a.warned[op.Key] = true
				a.p.Logf("warn", "alert %s: %v", op.Key, err)
			}
			continue
		}
		delete(a.warned, op.Key)
	}
	return failed
}

func (a *app) run(ctx context.Context) error {
	defer a.stop()
	return a.p.Run(ctx)
}

func main() {
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()
	if err := newApp().run(ctx); err != nil {
		log.Fatal(err)
	}
}
