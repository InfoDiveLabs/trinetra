package web

import (
	"fmt"
	"strings"
	"testing"
	"time"
)

func clockedNonces() (*nonceSet, *time.Time) {
	now := time.Unix(1_800_000_000, 0)
	s := newNonceSet()
	s.now = func() time.Time { return now }
	s.start = now
	return s, &now
}

func TestNonceBindsEveryField(t *testing.T) {
	s, now := clockedNonces()
	b := nonceBind{CSRF: "c", Plugin: "p", Action: "a", Perm: "docker.control", Verb: "restart", Node: "n", Container: "k", Target: "t"}
	alter := map[string]func(*nonceBind){
		"csrf":      func(x *nonceBind) { x.CSRF = "c2" },
		"plugin":    func(x *nonceBind) { x.Plugin = "p2" },
		"action":    func(x *nonceBind) { x.Action = "a2" },
		"node":      func(x *nonceBind) { x.Node = "" },
		"container": func(x *nonceBind) { x.Container = "" },
		"target":    func(x *nonceBind) { x.Target = "t2" },
		"perm":      func(x *nonceBind) { x.Perm = "host.power" },
		"verb":      func(x *nonceBind) { x.Verb = "kill" },
		"shift":     func(x *nonceBind) { x.Node, x.Container = "n\x00k", "" },
	}
	for name, f := range alter {
		n := s.mint(b)
		x := b
		f(&x)
		if s.takeU(n, x) {
			t.Errorf("%s: accepted under a changed %s", n, name)
		}
		if !s.takeU(n, b) {
			t.Errorf("%s: refused under its own binding", name)
		}
	}
	n := s.mint(b)
	*now = now.Add(nonceTTL + time.Second)
	if s.takeU(n, b) {
		t.Error("16 minutes old: accepted")
	}
}

func TestNonceRefusesNonCanonicalSpelling(t *testing.T) {
	s, _ := clockedNonces()
	b := nonceBind{CSRF: "c", Plugin: "p", Action: "a"}
	n := s.mint(b)
	ts, rest, _ := strings.Cut(n, ".")
	for _, v := range []string{"0" + n, "+" + n, ts + "." + strings.ToUpper(rest), n + ".", "", "x", ts} {
		if s.takeU(v, b) {
			t.Errorf("accepted %q", v)
		}
	}
	if !s.takeU(n, b) || s.takeU(n, b) {
		t.Error("canonical nonce must be accepted once")
	}
}

func TestNonceFromTheFutureRefused(t *testing.T) {
	s, _ := clockedNonces()
	b := nonceBind{CSRF: "c"}
	if s.takeU(s.sign(2, strings.Repeat("0", 32), b), b) {
		t.Error("accepted a nonce stamped after the set's clock")
	}
}

func TestNonceSurvivesClockStepBackBeforeUse(t *testing.T) {
	s, now := clockedNonces()
	b := nonceBind{CSRF: "c"}
	*now = now.Add(10 * time.Minute)
	n := s.mint(b)
	*now = now.Add(-time.Hour)
	if !s.takeU(n, b) {
		t.Error("a wall-clock step back refused a nonce minted moments earlier")
	}
}

func TestNoncesAreDistinct(t *testing.T) {
	s, _ := clockedNonces()
	b := nonceBind{CSRF: "c"}
	if s.mint(b) == s.mint(b) {
		t.Error("two mints in one second for one binding are equal")
	}
	if newNonceSet().mint(b) == "" {
		t.Error("empty nonce")
	}
}

func TestNonceKeyIsPerProcess(t *testing.T) {
	s1, _ := clockedNonces()
	s2, _ := clockedNonces()
	b := nonceBind{CSRF: "c"}
	if s2.takeU(s1.mint(b), b) {
		t.Error("a nonce from another key was accepted")
	}
}

func TestSpentNoncesFullFailsClosed(t *testing.T) {
	s, now := clockedNonces()
	b := func(i int) nonceBind { return nonceBind{CSRF: "c", Target: fmt.Sprint(i)} }
	b = func(i int) nonceBind { return nonceBind{CSRF: fmt.Sprint("c", i%4), Target: fmt.Sprint(i)} }
	for i := 0; i < nonceMax; i++ {
		if !s.takeU(s.mint(b(i)), b(i)) {
			t.Fatalf("take %d refused", i)
		}
	}
	extra := s.mint(b(-1))
	if s.takeU(extra, b(-1)) {
		t.Fatal("full spent set accepted a nonce")
	}
	*now = now.Add(nonceTTL)
	if s.takeU(s.mint(b(-2)), b(-2)) {
		t.Fatal("spent entries still live at exactly the lifetime: must refuse")
	}
	*now = now.Add(time.Second)
	if !s.takeU(s.mint(b(-3)), b(-3)) {
		t.Fatal("after the spent entries expired, a fresh nonce was refused")
	}
	if len(s.spent) != 1 {
		t.Errorf("expired entries not swept: %d", len(s.spent))
	}
}

func TestSpentEntryOutlivesNonce(t *testing.T) {
	s, now := clockedNonces()
	b := nonceBind{CSRF: "c"}
	n := s.mint(b)
	if !s.takeU(n, b) {
		t.Fatal("first take")
	}
	*now = now.Add(nonceTTL)
	for i := 0; i < nonceMax; i++ {
		s.spent[fmt.Sprint("filler", i)] = spentEntry{user: fmt.Sprint("f", i), exp: nonceTTL - time.Second}
	}
	if s.takeU(n, b) {
		t.Fatal("replay at the edge of the lifetime accepted after a sweep")
	}
}

func TestSpentNoncesUserCapFreesOnExpiry(t *testing.T) {
	s, now := clockedNonces()
	b := func(csrf string, i int) nonceBind { return nonceBind{CSRF: csrf, Target: fmt.Sprint(i)} }
	for i := 0; i < nonceUserMax; i++ {
		if !s.take(s.mint(b("a", i)), b("a", i), "alice") {
			t.Fatalf("alice take %d refused", i)
		}
	}
	if s.take(s.mint(b("a", -1)), b("a", -1), "alice") {
		t.Fatal("alice over her cap was accepted")
	}
	if !s.take(s.mint(b("b", 0)), b("b", 0), "bob") {
		t.Fatal("bob blocked by alice's cap")
	}
	*now = now.Add(nonceTTL + time.Second)
	if !s.take(s.mint(b("a", -2)), b("a", -2), "alice") {
		t.Fatal("alice refused after her entries expired")
	}
}

func (s *nonceSet) takeU(n string, b nonceBind) bool { return s.take(n, b, b.CSRF) }

func TestSpentNoncesPerUserCap(t *testing.T) {
	s, _ := clockedNonces()
	b := func(csrf string, i int) nonceBind { return nonceBind{CSRF: csrf, Target: fmt.Sprint(i)} }
	for i := 0; i < nonceUserMax; i++ {
		if !s.take(s.mint(b("login1", i)), b("login1", i), "alice") {
			t.Fatalf("take %d refused", i)
		}
	}
	if s.take(s.mint(b("login2", 0)), b("login2", 0), "alice") {
		t.Fatal("a second login of the same user got a fresh budget")
	}
	if !s.take(s.mint(b("login3", 0)), b("login3", 0), "bob") {
		t.Fatal("another user was blocked by alice's cap")
	}
}

func TestNonceClockStepBackCannotRevive(t *testing.T) {
	s, now := clockedNonces()
	t0 := *now
	b := func(i int) nonceBind { return nonceBind{CSRF: fmt.Sprint("c", i%4), Target: fmt.Sprint(i)} }
	victim := s.mint(b(0))
	if !s.takeU(victim, b(0)) {
		t.Fatal("first take")
	}
	for i := 1; i < nonceMax; i++ {
		if !s.takeU(s.mint(b(i)), b(i)) {
			t.Fatalf("take %d refused", i)
		}
	}
	*now = t0.Add(nonceTTL + time.Minute)
	if !s.takeU(s.mint(b(-1)), b(-1)) {
		t.Fatal("fresh nonce refused after every entry expired")
	}
	if _, kept := s.spent[victim]; kept {
		t.Fatal("expected the victim's entry to be swept")
	}
	*now = t0.Add(time.Minute)
	if s.takeU(victim, b(0)) {
		t.Fatal("replay accepted after the clock stepped back")
	}
	if !s.takeU(s.mint(b(-2)), b(-2)) {
		t.Fatal("a nonce minted after the step back was refused")
	}
}
