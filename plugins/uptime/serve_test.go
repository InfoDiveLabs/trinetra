package main

import (
	"encoding/json"
	"os"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin/capability"
	"github.com/InfoDiveLabs/trinetra/pkg/pluginsdk/pluginsdktest"
)

func loadContract(t *testing.T) capability.Contract {
	t.Helper()
	raw, err := os.ReadFile("contracts/checks@1.json")
	if err != nil {
		t.Fatal(err)
	}
	c, err := capability.ParseContract(raw)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func TestUptimeServesList(t *testing.T) {
	h := pluginsdktest.New(t, "uptime", perms, map[string]any{"checks": []string{"tcp a.test:1 name=alpha", "tls b.test name=beta"}})
	a := newApp(&Prober{})
	a.sched.jitter = func(time.Duration) time.Duration { return time.Hour }
	h.Start(a.p)
	t.Cleanup(a.sched.Stop)
	waitFor(t, "config applied", func() bool { cs, _ := a.store.Snapshot(); return len(cs) == 2 })

	raw, err := h.CallServe("checks@1", "list", "slo", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	m, ok := loadContract(t).Method("list")
	if !ok {
		t.Fatal("contract has no list")
	}
	if err := m.Response.Validate(raw); err != nil {
		t.Fatalf("reply %s: %v", raw, err)
	}
	var got struct {
		Checks []struct{ Name, Kind, Target string }
	}
	if err := json.Unmarshal(raw, &got); err != nil || len(got.Checks) != 2 {
		t.Fatalf("%s %v", raw, err)
	}
	if got.Checks[0].Name != "alpha" || got.Checks[0].Kind != "tcp" || got.Checks[0].Target != "a.test:1" {
		t.Fatalf("%+v", got.Checks[0])
	}
}

func TestUptimeContractMatchesPublishedNames(t *testing.T) {
	c := loadContract(t)
	used := map[string]bool{}
	for _, k := range []Kind{KindHTTP, KindTCP, KindTLS, KindDNS, KindDomain, KindSMTP, KindIMAP} {
		for _, n := range seriesNames(Check{Name: "web.prod", Kind: k}) {
			hit := false
			for _, s := range c.Series {
				if name, ok := capability.MatchSeries(s.Pattern, n); ok && name == "web.prod" {
					hit, used[s.Pattern] = true, true
				}
			}
			if !hit {
				t.Errorf("%s publishes %q, which no contract pattern matches", k, n)
			}
		}
	}
	for _, s := range c.Series {
		if !used[s.Pattern] {
			t.Errorf("pattern %s is published by no check kind", s.Pattern)
		}
	}
}
