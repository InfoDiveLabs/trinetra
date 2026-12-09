package pluginhost

import (
	"encoding/json"
	"errors"
	"fmt"
	"sort"
	"strings"
	"sync"
	"testing"

	"github.com/InfoDiveLabs/trinetra/internal/core"
	"github.com/InfoDiveLabs/trinetra/internal/plugin/capability"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type fakeCaps struct {
	bound map[string]capability.Bound
	err   map[string]error
}

func (f *fakeCaps) Resolve(consumer, ref string) (capability.Bound, error) {
	k := consumer + "|" + ref
	if err := f.err[k]; err != nil {
		return capability.Bound{}, err
	}
	b, ok := f.bound[k]
	if !ok {
		return capability.Bound{}, fmt.Errorf("%w: %s", protocol.ErrPermissionDenied, "not required")
	}
	return b, nil
}

type readLog struct {
	core.API
	mu   sync.Mutex
	read []string
	n    int
	long bool
}

func (c *readLog) Series(m string, from, to int64, res core.Resolution) ([]protocol.SeriesPoint, error) {
	c.mu.Lock()
	c.read = append(c.read, m)
	c.mu.Unlock()
	pts := make([]protocol.SeriesPoint, max(c.n, 1))
	if c.long {
		for i := range pts {
			pts[i] = protocol.SeriesPoint{TS: 1_800_000_000 + int64(i), Min: 123.45678901234567, Avg: 223.45678901234567, Max: 323.45678901234567}
		}
	}
	return pts, nil
}

const checksContract = `{"capability":"checks@1","minor":%d,"title":"Checks"%s,
 "series":[{"pattern":"check.<name>.up"}%s],
 "services":[{"method":"list","request":{"type":"object"},"response":{"type":"object"}}]}`

func capContract(t *testing.T, minor int, perms string) capability.Contract {
	t.Helper()
	if perms != "" {
		perms = `,"requires_permissions":[` + perms + `]`
	}
	later := ""
	if minor >= 1 {
		later = `,{"pattern":"check.<name>.latency_ms","since":1}`
	}
	c, err := capability.ParseContract([]byte(fmt.Sprintf(checksContract, minor, perms, later)))
	if err != nil {
		t.Fatal(err)
	}
	return c
}

type capRig struct {
	*hostRig
	caps *fakeCaps
	log  *readLog
}

func newCapRig(t *testing.T) *capRig {
	t.Helper()
	r := &capRig{hostRig: newHostRig(t), caps: &fakeCaps{bound: map[string]capability.Bound{}, err: map[string]error{}}, log: &readLog{}}
	r.h.d.Caps = r.caps
	r.h.d.Core = r.log
	r.h.d.Series.cap = 1000
	return r
}

func (r *capRig) consumer(t *testing.T, id, hostAPI string, perms ...manifest.Permission) {
	t.Helper()
	p := enabledPlugin(id, perms...)
	p.Manifest.HostAPI = hostAPI
	p.Manifest.Requires = []manifest.Requirement{{Capability: "checks@1"}}
	r.inv.add(p)
	if _, err := r.reg.Register(id, perms, false); err != nil {
		t.Fatal(err)
	}
	if _, err := r.h.Hello(id, identityReq(t, p.Manifest)); err != nil {
		t.Fatal(err)
	}
}

func (r *capRig) bind(consumer string, b capability.Bound) {
	r.caps.bound[consumer+"|checks@1"] = b
}

func (r *capRig) publish(provider string, names ...string) {
	m := map[string]float64{}
	for _, n := range names {
		m[n] = 1
	}
	r.h.d.Series.Publish(provider, protocol.PublishRequest{Metrics: m})
}

func (r *capRig) get(consumer, pattern string) (protocol.CapSeriesResponse, error) {
	return r.h.CapSeries(consumer, protocol.CapSeriesRequest{Capability: "checks@1", Pattern: pattern, From: 10, To: 20})
}

func keys(m map[string][]protocol.SeriesPoint) []string {
	var out []string
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

func TestCapSeriesReturnsContractNames(t *testing.T) {
	r := newCapRig(t)
	r.consumer(t, "cons", "^1.2")
	r.bind("cons", capability.Bound{Provider: "checker", Contract: capContract(t, 0, ""), Official: true})
	r.publish("checker", "check.web.up")
	resp, err := r.get("cons", "check.<name>.up")
	if err != nil {
		t.Fatal(err)
	}
	if got := keys(resp.Series); len(got) != 1 || got[0] != "check.web.up" || resp.Truncated {
		t.Fatalf("%v %+v", got, resp)
	}
	for k := range resp.Series {
		if strings.Contains(k, "checker") || strings.Contains(k, "plugin.") {
			t.Fatalf("leaked %q", k)
		}
	}
	if len(r.log.read) != 1 || r.log.read[0] != "plugin.checker.check.web.up" {
		t.Fatalf("%v", r.log.read)
	}
	if got, err := r.get("cons", "check.*.up"); err != nil || len(got.Series) != 1 {
		t.Fatalf("star: %v %v", got, err)
	}
	if got, err := r.get("cons", "check.web.up"); err != nil || len(got.Series) != 1 {
		t.Fatalf("literal: %v %v", got, err)
	}
}

func TestCapSeriesHidesNonContractSeries(t *testing.T) {
	r := newCapRig(t)
	r.consumer(t, "cons", "^1.2")
	r.bind("cons", capability.Bound{Provider: "checker", Contract: capContract(t, 1, ""), Official: true})
	r.publish("checker", "internal.x", "check.web.up", "check.web.secret")
	resp, err := r.get("cons", "check.*.up")
	if err != nil || len(resp.Series) != 1 {
		t.Fatalf("%v %v", resp, err)
	}
	for _, q := range []string{"internal.*", "internal.x", "*", "check.*", "<name>"} {
		if _, err := r.get("cons", q); err == nil {
			t.Fatalf("%q accepted", q)
		}
	}
	for _, m := range r.log.read {
		if strings.Contains(m, "internal") || strings.Contains(m, "secret") {
			t.Fatalf("read %q", m)
		}
	}
}

func TestCapSeriesHonoursSince(t *testing.T) {
	r := newCapRig(t)
	r.consumer(t, "cons", "^1.2")
	r.bind("cons", capability.Bound{Provider: "checker", Contract: capContract(t, 0, ""), Official: true})
	r.publish("checker", "check.web.up", "check.web.latency_ms")
	if _, err := r.get("cons", "check.web.latency_ms"); err == nil {
		t.Fatal("series newer than the contract served")
	}
	r.bind("cons", capability.Bound{Provider: "checker", Contract: capContract(t, 1, ""), Official: true})
	resp, err := r.get("cons", "check.web.latency_ms")
	if err != nil || len(resp.Series) != 1 {
		t.Fatalf("%v %v", resp, err)
	}
}

func TestCapSeriesUnbound(t *testing.T) {
	r := newCapRig(t)
	r.consumer(t, "cons", "^1.2")
	r.caps.err["cons|checks@1"] = fmt.Errorf("%w: checks@1 is not available: no provider installed", protocol.ErrUnavailable)
	_, err := r.get("cons", "check.*.up")
	if !errors.Is(err, protocol.ErrUnavailable) || !strings.Contains(err.Error(), "checks@1 is not available: no provider installed") {
		t.Fatalf("%v", err)
	}
	r.h.d.Caps = nil
	if _, err := r.get("cons", "check.*.up"); !errors.Is(err, protocol.ErrUnavailable) {
		t.Fatalf("nil caps: %v", err)
	}
}

func TestCapSeriesNeedsNoMetricsRead(t *testing.T) {
	r := newCapRig(t)
	r.consumer(t, "cons", "^1.2")
	r.bind("cons", capability.Bound{Provider: "checker", Contract: capContract(t, 0, ""), Official: true})
	r.publish("checker", "check.web.up")
	if _, err := r.get("cons", "check.*.up"); err != nil {
		t.Fatal(err)
	}
}

func TestCapSeriesRequiresContractPermission(t *testing.T) {
	r := newCapRig(t)
	r.consumer(t, "cons", "^1.2")
	r.consumer(t, "dock", "^1.2", manifest.PermDockerRead)
	b := capability.Bound{Provider: "checker", Contract: capContract(t, 0, `"docker.read"`), Official: true}
	r.bind("cons", b)
	r.bind("dock", b)
	r.publish("checker", "check.web.up")
	if _, err := r.get("cons", "check.*.up"); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("%v", err)
	}
	if len(r.log.read) != 0 {
		t.Fatal("read before permission check")
	}
	if _, err := r.get("dock", "check.*.up"); err != nil {
		t.Fatal(err)
	}
}

func TestCapSeriesUnofficialNeedsProviderReadPermissions(t *testing.T) {
	r := newCapRig(t)
	r.consumer(t, "cons", "^1.2")
	r.consumer(t, "fleet", "^1.2", manifest.PermFleetRead)
	granted := []manifest.Permission{manifest.PermFleetRead, manifest.PermNetOutbound, manifest.PermMetricsPublish}
	unofficial := capability.Bound{Provider: "checker", Contract: capContract(t, 0, ""), ProviderGranted: granted}
	r.bind("cons", unofficial)
	r.bind("fleet", unofficial)
	r.publish("checker", "check.web.up")
	if _, err := r.get("cons", "check.*.up"); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("unofficial: %v", err)
	}
	if _, err := r.get("fleet", "check.*.up"); err != nil {
		t.Fatalf("holds fleet.read: %v", err)
	}
	unofficial.Explicit = true
	r.bind("cons", unofficial)
	if _, err := r.get("cons", "check.*.up"); err != nil {
		t.Fatalf("explicit binding: %v", err)
	}
	unofficial.Explicit, unofficial.Official = false, true
	r.bind("cons", unofficial)
	if _, err := r.get("cons", "check.*.up"); err != nil {
		t.Fatalf("official: %v", err)
	}
}

func TestCapSeriesTruncatesAt500(t *testing.T) {
	r := newCapRig(t)
	r.consumer(t, "cons", "^1.2")
	r.bind("cons", capability.Bound{Provider: "checker", Contract: capContract(t, 0, ""), Official: true})
	var names []string
	for i := 0; i < 600; i++ {
		names = append(names, fmt.Sprintf("check.n%03d.up", i))
	}
	r.publish("checker", names...)
	resp, err := r.get("cons", "check.*.up")
	if err != nil || len(resp.Series) != protocol.MaxCapSeries || !resp.Truncated {
		t.Fatalf("%d %v %v", len(resp.Series), resp.Truncated, err)
	}
	if _, ok := resp.Series["check.n499.up"]; !ok {
		t.Fatal("not the first 500 in order")
	}
	if _, ok := resp.Series["check.n500.up"]; ok {
		t.Fatal("kept past the cap")
	}
}

func TestCapSeriesBelowHostAPI12(t *testing.T) {
	r := newCapRig(t)
	r.consumer(t, "old", "^1.1")
	r.bind("old", capability.Bound{Provider: "checker", Contract: capContract(t, 0, ""), Official: true})
	if _, err := r.get("old", "check.*.up"); !errors.Is(err, protocol.ErrPermissionDenied) {
		t.Fatalf("%v", err)
	}
}

func TestCapSeriesBeforeHelloRefused(t *testing.T) {
	r := newCapRig(t)
	r.enableNoHello(t, "cons")
	r.bind("cons", capability.Bound{Provider: "checker", Contract: capContract(t, 0, ""), Official: true})
	_, err := r.get("cons", "check.*.up")
	if !errors.Is(err, protocol.ErrPermissionDenied) || !strings.Contains(err.Error(), "has not completed hello") {
		t.Fatalf("%v", err)
	}
}

func TestSeriesGateNames(t *testing.T) {
	r := newCapRig(t)
	r.publish("p", "b", "a")
	got := r.h.d.Series.Names("p")
	if len(got) != 2 || got[0] != "a" || got[1] != "b" {
		t.Fatalf("%v", got)
	}
	got[0] = "z"
	if r.h.d.Series.Names("p")[0] != "a" {
		t.Fatal("aliased")
	}
}

func publishMany(r *capRig, n int) {
	var names []string
	for i := 0; i < n; i++ {
		names = append(names, fmt.Sprintf("check.n%03d.up", i))
	}
	r.publish("checker", names...)
}

func TestCapSeriesByteBudgetTruncates(t *testing.T) {
	r := newCapRig(t)
	r.consumer(t, "cons", "^1.2")
	r.bind("cons", capability.Bound{Provider: "checker", Contract: capContract(t, 0, ""), Official: true})
	publishMany(r, 100)
	r.log.n = 2000
	resp, err := r.get("cons", "check.*.up")
	if err != nil || !resp.Truncated || len(resp.Series) == 0 || len(resp.Series) >= 100 {
		t.Fatalf("%d %v %v", len(resp.Series), resp.Truncated, err)
	}
	b, _ := json.Marshal(resp)
	if len(b) > protocol.MaxMessageBytes {
		t.Fatalf("response %d bytes", len(b))
	}
}

func TestCapSeriesLongMantissaStaysInFrame(t *testing.T) {
	r := newCapRig(t)
	r.consumer(t, "cons", "^1.2")
	r.bind("cons", capability.Bound{Provider: "checker", Contract: capContract(t, 0, ""), Official: true})
	publishMany(r, 100)
	r.log.n, r.log.long = 2000, true
	resp, err := r.get("cons", "check.*.up")
	if err != nil || !resp.Truncated || len(resp.Series) == 0 {
		t.Fatalf("%d %v %v", len(resp.Series), resp.Truncated, err)
	}
	b, _ := json.Marshal(resp)
	if len(b)+1 > protocol.MaxMessageBytes {
		t.Fatalf("response %d bytes", len(b))
	}
}

func TestCapSeriesSingleSeriesOverBudget(t *testing.T) {
	r := newCapRig(t)
	r.consumer(t, "cons", "^1.2")
	r.bind("cons", capability.Bound{Provider: "checker", Contract: capContract(t, 0, ""), Official: true})
	r.publish("checker", "check.web.up")
	r.log.n = 40000
	if _, err := r.get("cons", "check.*.up"); !errors.Is(err, protocol.ErrTooLarge) {
		t.Fatalf("%v", err)
	}
}

func TestCapSeriesTenDaysAtOneMinute(t *testing.T) {
	r := newCapRig(t)
	r.consumer(t, "cons", "^1.2")
	r.bind("cons", capability.Bound{Provider: "checker", Contract: capContract(t, 0, ""), Official: true})
	r.publish("checker", "check.web.up")
	r.log.n = 10 * 24 * 60
	resp, err := r.get("cons", "check.*.up")
	if err != nil || resp.Truncated || len(resp.Series["check.web.up"]) != r.log.n {
		t.Fatalf("%v %v", resp.Truncated, err)
	}
}

func TestCapSeriesUnofficialDenialHidesProvider(t *testing.T) {
	r := newCapRig(t)
	r.consumer(t, "cons", "^1.2")
	r.bind("cons", capability.Bound{Provider: "checker", Contract: capContract(t, 0, ""), ProviderGranted: []manifest.Permission{manifest.PermFleetRead}})
	_, err := r.get("cons", "check.*.up")
	if !errors.Is(err, protocol.ErrPermissionDenied) || strings.Contains(err.Error(), "checker") {
		t.Fatalf("%v", err)
	}
}

func TestCapSeriesNineHundredKiBSeriesFits(t *testing.T) {
	r := newCapRig(t)
	r.consumer(t, "cons", "^1.2")
	r.bind("cons", capability.Bound{Provider: "checker", Contract: capContract(t, 0, ""), Official: true})
	r.publish("checker", "check.web.up")
	r.log.n = 28000
	resp, err := r.get("cons", "check.*.up")
	if err != nil || resp.Truncated || len(resp.Series["check.web.up"]) != r.log.n {
		t.Fatalf("%v %v", resp.Truncated, err)
	}
	b, _ := json.Marshal(resp)
	if len(b) < 900<<10 || len(b)+1 > protocol.MaxMessageBytes {
		t.Fatalf("response %d bytes", len(b))
	}
}
