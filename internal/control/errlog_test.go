package control

import (
	"bufio"
	"io"
	"log"
	"log/slog"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/errlog"
	"github.com/InfoDiveLabs/trinetra/internal/safego"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type panicOnceAPI struct {
	fakeAPI
	n atomic.Int32
}

func (p *panicOnceAPI) Snapshot() (protocol.DashboardView, error) {
	if p.n.Add(1) == 1 {
		panic("handler boom")
	}
	return p.fakeAPI.Snapshot()
}

func helloConn(t *testing.T, addr string) (net.Conn, *bufio.Reader) {
	t.Helper()
	c, err := net.Dial("tcp", addr)
	if err != nil {
		t.Fatal(err)
	}
	_ = c.SetDeadline(time.Now().Add(10 * time.Second))
	if err := writeFrame(c, hello{Hello: helloMagic, Version: ProtocolVersion}); err != nil {
		t.Fatal(err)
	}
	r := bufio.NewReader(c)
	var h hello
	if err := readFrame(r, &h); err != nil {
		t.Fatal(err)
	}
	return c, r
}

func TestControlConnPanicKeepsListener(t *testing.T) {
	j := errlog.Open(errlog.Options{Dir: t.TempDir()})
	prev, pw, pf := slog.Default(), log.Writer(), log.Flags()
	errlog.Setup(io.Discard, j)
	t.Cleanup(func() {
		j.Close()
		slog.SetDefault(prev)
		log.SetOutput(pw)
		log.SetFlags(pf)
	})
	safego.Init(safego.Config{
		Report:   func(p safego.Panic) { errlog.For(p.Component).Panic(p.Value, p.Stack, p.Frame) },
		Policies: map[string]safego.Policy{"control": safego.Stop},
	})

	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	api := &panicOnceAPI{fakeAPI: fakeAPI{snapshot: protocol.DashboardView{CPU: 7}}}
	go func() { _ = Serve(api, ln, "") }()

	c1, r1 := helloConn(t, ln.Addr().String())
	defer c1.Close()
	if err := writeFrame(c1, request{ID: 1, Method: "Snapshot", Params: []byte("{}")}); err != nil {
		t.Fatal(err)
	}
	var resp response
	if err := readFrame(r1, &resp); err == nil {
		t.Fatalf("panicking connection answered: %+v", resp)
	}

	c2, r2 := helloConn(t, ln.Addr().String())
	defer c2.Close()
	if err := writeFrame(c2, request{ID: 2, Method: "Snapshot", Params: []byte("{}")}); err != nil {
		t.Fatal(err)
	}
	if err := readFrame(r2, &resp); err != nil || !resp.OK {
		t.Fatalf("second connection: resp %+v, err %v", resp, err)
	}

	j.Flush(2 * time.Second)
	n := 0
	if err := errlog.Scan(j.Dir(), func(r errlog.Record) bool {
		if r.Component == "control" && r.Stack != "" {
			n++
		}
		return true
	}); err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatalf("control panic records = %d, want 1", n)
	}
}
