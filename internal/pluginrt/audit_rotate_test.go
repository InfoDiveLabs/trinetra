package pluginrt

import (
	"os"
	"path/filepath"
	"slices"
	"strconv"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/pluginhost"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
)

func smallAuditLimit(t *testing.T, n int64) {
	t.Helper()
	prev := plugin.AuditMaxBytes
	plugin.AuditMaxBytes = n
	t.Cleanup(func() { plugin.AuditMaxBytes = prev })
}

func auditFiles(t *testing.T, dir string) []string {
	t.Helper()
	ents, err := os.ReadDir(dir)
	if err != nil {
		t.Fatal(err)
	}
	var names []string
	for _, e := range ents {
		if strings.HasPrefix(e.Name(), plugin.AuditFileName) {
			names = append(names, e.Name())
		}
	}
	return names
}

func entry(i int) plugin.AuditEntry {
	return plugin.AuditEntry{TS: int64(i), Actor: "daemon", Action: "plugin.action", Plugin: "demo", Detail: "n" + strconv.Itoa(i)}
}

func TestAuditRotatesAtLimit(t *testing.T) {
	smallAuditLimit(t, 250)
	s, state, _ := newStore(t)
	dir := filepath.Join(state, "plugins")
	p := filepath.Join(dir, plugin.AuditFileName)

	i := 0
	for {
		if err := s.AppendAudit(entry(i)); err != nil {
			t.Fatal(err)
		}
		i++
		if _, err := os.Stat(p + ".1"); err == nil {
			break
		}
		if i > 50 {
			t.Fatal("never rotated")
		}
	}
	cur, _ := os.ReadFile(p)
	old, _ := os.ReadFile(p + ".1")
	if strings.Count(string(cur), "\n") != 1 || !strings.Contains(string(cur), `"n`+strconv.Itoa(i-1)+`"`) {
		t.Fatalf("the write that passed the limit did not land alone in a new file: %q", cur)
	}
	if !strings.Contains(string(old), `"n0"`) || strings.Contains(string(old), `"n`+strconv.Itoa(i-1)+`"`) || int64(len(old)) > plugin.AuditMaxBytes {
		t.Fatalf(".1 = %q", old)
	}
	if got := auditFiles(t, dir); !slices.Equal(got, []string{"audit.jsonl", "audit.jsonl.1"}) {
		t.Fatalf("after the first rotation: %v", got)
	}

	for rotations := 1; rotations < 4; i++ {
		before, _ := os.ReadFile(p)
		if err := s.AppendAudit(entry(i)); err != nil {
			t.Fatal(err)
		}
		if after, _ := os.ReadFile(p); len(after) < len(before) {
			rotations++
		}
	}
	if got := auditFiles(t, dir); !slices.Equal(got, []string{"audit.jsonl", "audit.jsonl.1", "audit.jsonl.2", "audit.jsonl.3"}) {
		t.Fatalf("after four rotations: %v", got)
	}
	for _, n := range auditFiles(t, dir) {
		fi, err := os.Stat(filepath.Join(dir, n))
		if err != nil || fi.Mode().Perm() != 0o600 {
			t.Fatalf("%s: %v %v", n, fi.Mode(), err)
		}
	}
	if b, _ := os.ReadFile(p + ".3"); strings.Contains(string(b), `"n0"`) {
		t.Fatal("the oldest file was not replaced")
	}
}

func TestAuditRotationFailureIsAnError(t *testing.T) {
	if os.Geteuid() == 0 {
		t.Skip("root ignores directory permissions")
	}
	smallAuditLimit(t, 250)
	s, state, _ := newStore(t)
	dir := filepath.Join(state, "plugins")
	for i := 0; i < 2; i++ {
		if err := s.AppendAudit(entry(i)); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.Chmod(dir, 0o500); err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = os.Chmod(dir, 0o700) })

	big := entry(9)
	big.Detail = strings.Repeat("x", 200)
	if err := s.AppendAudit(big); err == nil {
		t.Fatal("a rotation that cannot rename returned no error")
	}

	scope := manifest.Scope{Perms: map[manifest.Permission]manifest.PermScope{manifest.PermDockerPrune: {Verbs: []string{"dangling"}}}}
	a := pluginhost.NewActions(pluginhost.ActionDeps{
		Scope: func(string) (manifest.Scope, bool) { return scope, true },
		Own:   func() pluginhost.Own { return pluginhost.Own{} },
		Audit: s.AppendAudit,
		Now:   time.Now,
	})
	c := pluginhost.Call{Plugin: "pr", Perm: manifest.PermDockerPrune, Verb: "dangling", Target: "host", Kind: pluginhost.KindHost}
	tk, err := a.Mint(pluginhost.Ticket{Plugin: "pr", Perm: c.Perm, Verb: c.Verb, Target: c.Target, User: "alice", Via: "web"})
	if err != nil {
		t.Fatal(err)
	}
	c.Ticket = tk
	called := false
	run, err := a.Begin(c)
	if err == nil {
		_ = run.Do(func() error { called = true; return nil })
	}
	if err == nil || !strings.Contains(err.Error(), "the audit log could not be written") || called {
		t.Fatalf("Begin = %v, seam called = %v", err, called)
	}
}

func TestAuditAppendWaitsForOtherProcessesLock(t *testing.T) {
	s, state, _ := newStore(t)
	if err := s.AppendAudit(entry(0)); err != nil {
		t.Fatal(err)
	}
	f, err := os.OpenFile(filepath.Join(state, "plugins", auditLockName), os.O_RDWR, 0)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	if err := syscall.Flock(int(f.Fd()), syscall.LOCK_EX); err != nil {
		t.Fatal(err)
	}
	done := make(chan error, 1)
	go func() { done <- s.AppendAudit(entry(1)) }()
	select {
	case err := <-done:
		t.Fatalf("appended while another holder had the lock: %v", err)
	case <-time.After(200 * time.Millisecond):
	}
	_ = syscall.Flock(int(f.Fd()), syscall.LOCK_UN)
	if err := <-done; err != nil {
		t.Fatal(err)
	}
}
