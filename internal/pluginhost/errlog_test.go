package pluginhost

import (
	"bytes"
	"log"
	"log/slog"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/safego"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type syncBuf struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (s *syncBuf) Write(p []byte) (int, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.Write(p)
}

func (s *syncBuf) String() string {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.b.String()
}

var safegoOnce sync.Once

func withJournal(t *testing.T) (*syncBuf, func() []errlog.Record) {
	t.Helper()
	safegoOnce.Do(func() {
		safego.Init(safego.Config{Report: func(p safego.Panic) { errlog.For(p.Component).Panic(p.Value, p.Stack, p.Frame) }})
	})
	buf := &syncBuf{}
	j := errlog.Open(errlog.Options{Dir: t.TempDir()})
	prev, pw, pf := slog.Default(), log.Writer(), log.Flags()
	errlog.Setup(buf, j)
	t.Cleanup(func() {
		j.Close()
		slog.SetDefault(prev)
		log.SetOutput(pw)
		log.SetFlags(pf)
	})
	return buf, func() []errlog.Record {
		j.Flush(2 * time.Second)
		var out []errlog.Record
		if err := errlog.Scan(j.Dir(), func(r errlog.Record) bool { out = append(out, r); return true }); err != nil {
			t.Fatal(err)
		}
		return out
	}
}

func TestHostConnPanicKeepsSocket(t *testing.T) {
	_, records := withJournal(t)
	inv := newFakeInv()
	ip := enabledPlugin("probe", manifest.PermMetricsPublish)
	inv.add(ip)
	var n atomic.Int32
	s, err := NewService(ServiceDeps{
		StateDir: t.TempDir(), Inventory: func() plugin.Inventory { return inv }, Core: &fakeCore{},
		NodeID: "n1", CoreVersion: "v1",
		Submit: func(int64, map[string]float64) bool {
			if n.Add(1) == 1 {
				panic("submit boom")
			}
			return true
		},
	})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { s.Close() })
	if err := s.Listen(sockDir(t)); err != nil {
		t.Fatal(err)
	}
	tok, err := s.Register("probe", []manifest.Permission{manifest.PermMetricsPublish}, false)
	if err != nil {
		t.Fatal(err)
	}
	c1, msg := dialHost(t, s.HostSocket(), tok)
	if msg != "" {
		t.Fatal(msg)
	}
	if r := c1.call(t, protocol.MethodHello, identityReq(t, ip.Manifest)); !r.OK {
		t.Fatalf("hello: %+v", r)
	}
	if err := protocol.WriteFrame(c1.conn, protocol.Request{ID: 2, Method: protocol.MethodPublishSeries, Params: []byte(`{"metrics":{"a":1}}`)}); err != nil {
		t.Fatal(err)
	}
	var resp protocol.Response
	if err := protocol.ReadFrame(c1.r, &resp); err == nil {
		t.Fatalf("panicking connection answered: %+v", resp)
	}

	c2, msg := dialHost(t, s.HostSocket(), tok)
	if msg != "" {
		t.Fatal(msg)
	}
	if r := c2.call(t, protocol.MethodHello, identityReq(t, ip.Manifest)); !r.OK {
		t.Fatalf("hello after panic: %+v", r)
	}
	if r := c2.call(t, protocol.MethodPublishSeries, protocol.PublishRequest{Metrics: map[string]float64{"a": 1}}); !r.OK {
		t.Fatalf("publish after panic: %+v", r)
	}
	var panics int
	for _, r := range records() {
		if r.Stack != "" {
			panics++
		}
	}
	if panics != 1 {
		t.Fatalf("panic records = %d, want 1", panics)
	}
}
