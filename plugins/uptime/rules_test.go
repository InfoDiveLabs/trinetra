package main

import "testing"

func up() Result   { return Result{OK: true} }
func down() Result { return Result{Detail: "boom"} }
func cert(days float64, ok bool) Result {
	return Result{OK: ok, HasCert: true, CertDays: days}
}

func kinds(ops []Op) []string {
	var out []string
	for _, o := range ops {
		if o.Resolve {
			out = append(out, "resolve:"+o.Key)
		} else {
			out = append(out, o.Severity+":"+o.Key)
		}
	}
	return out
}

func eq(t *testing.T, got []Op, want ...string) {
	t.Helper()
	g := kinds(got)
	if len(g) != len(want) {
		t.Fatalf("ops = %v, want %v", g, want)
	}
	for i := range g {
		if g[i] != want[i] {
			t.Fatalf("ops = %v, want %v", g, want)
		}
	}
}

func TestDownAfterNRuns(t *testing.T) {
	r := NewRules()
	c := Check{Name: "web", Kind: KindHTTP}
	eq(t, r.Observe(c, down(), 3, 14, 30))
	eq(t, r.Observe(c, down(), 3, 14, 30))
	eq(t, r.Observe(c, down(), 3, 14, 30), "critical:check.web.down")
	eq(t, r.Observe(c, down(), 3, 14, 30))
	eq(t, r.Observe(c, up(), 3, 14, 30), "resolve:check.web.down")
	eq(t, r.Observe(c, up(), 3, 14, 30))
}

func TestDownCounterResetsOnSuccess(t *testing.T) {
	r := NewRules()
	c := Check{Name: "web", Kind: KindHTTP}
	r.Observe(c, down(), 3, 14, 30)
	r.Observe(c, down(), 3, 14, 30)
	r.Observe(c, up(), 3, 14, 30)
	eq(t, r.Observe(c, down(), 3, 14, 30))
	eq(t, r.Observe(c, down(), 3, 14, 30))
	eq(t, r.Observe(c, down(), 3, 14, 30), "critical:check.web.down")
}

func TestDownThresholdLoweredRaisesWithoutNewFailure(t *testing.T) {
	r := NewRules()
	c := Check{Name: "web", Kind: KindTCP}
	r.Observe(c, down(), 5, 14, 30)
	r.Observe(c, down(), 5, 14, 30)
	eq(t, r.Observe(c, down(), 2, 14, 30), "critical:check.web.down")
}

func TestCertExpiringRaisesAndResolves(t *testing.T) {
	r := NewRules()
	c := Check{Name: "site", Kind: KindTLS}
	eq(t, r.Observe(c, cert(40, true), 3, 14, 30))
	eq(t, r.Observe(c, cert(13.5, true), 3, 14, 30), "warning:cert.site.expiring")
	eq(t, r.Observe(c, cert(12, true), 3, 14, 30))
	eq(t, r.Observe(c, cert(89, true), 3, 14, 30), "resolve:cert.site.expiring")
	eq(t, r.Observe(c, cert(89, true), 3, 14, 30))
}

func TestCertAlertSurvivesFailedProbeWithoutCert(t *testing.T) {
	r := NewRules()
	c := Check{Name: "site", Kind: KindTLS}
	eq(t, r.Observe(c, cert(5, true), 1, 14, 30), "warning:cert.site.expiring")
	eq(t, r.Observe(c, down(), 3, 14, 30))
}

func TestExpiredCertRaisesCertAndDown(t *testing.T) {
	r := NewRules()
	c := Check{Name: "site", Kind: KindTLS}
	eq(t, r.Observe(c, cert(-1, false), 1, 14, 30), "critical:check.site.down", "warning:cert.site.expiring")
}

func TestForgetResolvesActive(t *testing.T) {
	r := NewRules()
	c := Check{Name: "web", Kind: KindTLS}
	r.Observe(c, cert(1, false), 1, 14, 30)
	eq(t, r.Forget("web"), "resolve:check.web.down", "resolve:cert.web.expiring")
	eq(t, r.Forget("web"))
}

func TestRevertRetriesRaise(t *testing.T) {
	r := NewRules()
	c := Check{Name: "web", Kind: KindTCP}
	ops := r.Observe(c, down(), 1, 14, 30)
	r.Revert(ops[0])
	eq(t, r.Observe(c, down(), 1, 14, 30), "critical:check.web.down")
}

func domain(days float64, ok bool) Result {
	return Result{OK: ok, HasDomain: true, DomainDays: days}
}

func TestDomainExpiringAlert(t *testing.T) {
	r := NewRules()
	c := Check{Name: "mine", Kind: KindDomain, Target: "example.com"}
	eq(t, r.Observe(c, domain(90, true), 3, 14, 30))
	eq(t, r.Observe(c, domain(30, true), 3, 14, 30), "warning:domain.mine.expiring")
	eq(t, r.Observe(c, domain(20, true), 3, 14, 30))
	eq(t, r.Observe(c, domain(365, true), 3, 14, 30), "resolve:domain.mine.expiring")
	eq(t, r.Observe(c, domain(365, true), 3, 14, 30))
	eq(t, r.Observe(c, domain(-2, false), 1, 14, 30), "critical:check.mine.down", "warning:domain.mine.expiring")
	eq(t, r.Forget("mine"), "resolve:check.mine.down", "resolve:domain.mine.expiring")
}

func TestFailingDomainCheckGoesDownAfterRuns(t *testing.T) {
	r := NewRules()
	c := Check{Name: "gh", Kind: KindDomain, Target: "github.com"}
	timedOut := Result{Detail: "RDAP lookup timed out"}
	eq(t, r.Observe(c, timedOut, 3, 14, 30))
	eq(t, r.Observe(c, timedOut, 3, 14, 30))
	eq(t, r.Observe(c, timedOut, 3, 14, 30), "critical:check.gh.down")
	eq(t, r.Observe(c, timedOut, 3, 14, 30))
	eq(t, r.Observe(c, domain(200, true), 3, 14, 30), "resolve:check.gh.down")
}

func TestDomainRevert(t *testing.T) {
	r := NewRules()
	c := Check{Name: "mine", Kind: KindDomain}
	ops := r.Observe(c, domain(5, true), 3, 14, 30)
	r.Revert(ops[0])
	eq(t, r.Observe(c, domain(5, true), 3, 14, 30), "warning:domain.mine.expiring")
}
