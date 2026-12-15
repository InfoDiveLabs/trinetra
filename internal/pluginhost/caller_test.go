package pluginhost

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"net"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type fakePlugin struct {
	sock     string
	tok      string
	handler  func(req protocol.Request) (any, string)
	calls    atomic.Int64
	hold     chan struct{}
	badHello bool
	bigReply bool
}

func startFakePlugin(t *testing.T, inv *fakeInv, id string) *fakePlugin {
	t.Helper()
	fp := &fakePlugin{sock: filepath.Join(sockDir(t), "p.sock"), tok: "secret-token", hold: make(chan struct{})}
	ln, err := net.Listen("unix", fp.sock)
	if err != nil {
		t.Fatal(err)
	}
	var wg sync.WaitGroup
	t.Cleanup(func() {
		select {
		case <-fp.hold:
		default:
			close(fp.hold)
		}
		ln.Close()
		wg.Wait()
	})
	wg.Add(1)
	go func() {
		defer wg.Done()
		for {
			conn, err := ln.Accept()
			if err != nil {
				return
			}
			wg.Add(1)
			go func() {
				defer wg.Done()
				defer conn.Close()
				fp.serve(conn)
			}()
		}
	}()
	inv.setEndpoint(id, fp.sock, fp.tok)
	return fp
}

func (fp *fakePlugin) serve(conn net.Conn) {
	r := bufio.NewReader(conn)
	var h protocol.Hello
	if protocol.ReadFrame(r, &h) != nil {
		return
	}
	if h.Token != fp.tok {
		_ = protocol.WriteFrame(conn, protocol.Response{Error: "bad token"})
		return
	}
	if fp.badHello {
		_ = protocol.WriteFrame(conn, protocol.Hello{Hello: "not-trinetra", Version: 1})
		return
	}
	_ = protocol.WriteFrame(conn, protocol.Hello{Hello: protocol.PluginHelloMagic, Version: protocol.PluginProtocolVersion})
	var req protocol.Request
	if protocol.ReadFrame(r, &req) != nil {
		return
	}
	fp.calls.Add(1)
	if fp.bigReply {
		_, _ = conn.Write([]byte(`{"id":1,"ok":true,"result":"` + strings.Repeat("x", protocol.MaxMessageBytes) + `"}` + "\n"))
		return
	}
	var res any = map[string]any{}
	errMsg := ""
	if fp.handler != nil {
		res, errMsg = fp.handler(req)
	}
	if errMsg != "" {
		_ = protocol.WriteFrame(conn, protocol.Response{ID: req.ID, Error: errMsg})
		return
	}
	b, _ := json.Marshal(res)
	_ = protocol.WriteFrame(conn, protocol.Response{ID: req.ID, OK: true, Result: b})
}

func callerRig(t *testing.T) (*Caller, *fakeInv, *fakePlugin) {
	inv := newFakeInv()
	fp := startFakePlugin(t, inv, "probe")
	return NewCaller(func() plugin.Inventory { return inv }), inv, fp
}

func TestCallerRenderSlot(t *testing.T) {
	c, _, fp := callerRig(t)
	fp.handler = func(req protocol.Request) (any, string) {
		var sr protocol.SlotRequest
		_ = json.Unmarshal(req.Params, &sr)
		return protocol.RenderResult{Widgets: []protocol.Widget{{Kind: protocol.WidgetText, Title: sr.SlotID}}}, ""
	}
	out, err := c.RenderSlot(context.Background(), "probe", protocol.SlotRequest{Slot: manifest.SlotNavPage, SlotID: "main"})
	if err != nil || len(out.Widgets) != 1 || out.Widgets[0].Title != "main" {
		t.Fatalf("%+v %v", out, err)
	}
	fp.handler = func(protocol.Request) (any, string) { return nil, "boom" }
	if _, err := c.InvokeAction(context.Background(), "probe", protocol.ActionRequest{Action: "x"}); err == nil || err.Error() != "boom" {
		t.Fatalf("%v", err)
	}
	fp.handler = func(protocol.Request) (any, string) {
		return protocol.ValidateConfigResult{Errors: map[string]string{"url": "bad"}}, ""
	}
	fe, err := c.ValidateConfig(context.Background(), "probe", map[string]json.RawMessage{"url": json.RawMessage(`"x"`)})
	if err != nil || fe["url"] != "bad" {
		t.Fatalf("%v %v", fe, err)
	}
}

func TestCallerRenderSlotDeadline(t *testing.T) {
	c, _, fp := callerRig(t)
	fp.handler = func(protocol.Request) (any, string) {
		<-fp.hold
		return nil, ""
	}
	start := time.Now()
	err := c.Call(context.Background(), "probe", protocol.CallRenderSlot, protocol.SlotRequest{}, nil, 200*time.Millisecond)
	if !errors.Is(err, protocol.ErrDeadline) {
		t.Fatalf("%v", err)
	}
	if el := time.Since(start); el > 400*time.Millisecond {
		t.Fatalf("took %v", el)
	}
}

func TestCallerRejectsOversizedResponse(t *testing.T) {
	c, _, fp := callerRig(t)
	fp.bigReply = true
	err := c.Call(context.Background(), "probe", protocol.CallRenderSlot, protocol.SlotRequest{}, nil, 2*time.Second)
	if !errors.Is(err, protocol.ErrTooLarge) {
		t.Fatalf("%v", err)
	}
}

func TestCallerBusyWhenInflightFull(t *testing.T) {
	c, _, fp := callerRig(t)
	fp.handler = func(protocol.Request) (any, string) {
		<-fp.hold
		return nil, ""
	}
	var wg sync.WaitGroup
	for i := 0; i < protocol.MaxInflightCalls; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			_ = c.Call(context.Background(), "probe", protocol.CallRenderSlot, protocol.SlotRequest{}, nil, 3*time.Second)
		}()
	}
	deadline := time.Now().Add(2 * time.Second)
	for fp.calls.Load() < int64(protocol.MaxInflightCalls) && time.Now().Before(deadline) {
		time.Sleep(5 * time.Millisecond)
	}
	err := c.Call(context.Background(), "probe", protocol.CallRenderSlot, protocol.SlotRequest{}, nil, time.Second)
	if !errors.Is(err, protocol.ErrBusy) {
		t.Fatalf("%v", err)
	}
	close(fp.hold)
	wg.Wait()
	if err := c.Call(context.Background(), "probe", protocol.CallRenderSlot, protocol.SlotRequest{}, nil, time.Second); err != nil {
		t.Fatalf("after release: %v", err)
	}
}

func TestOnEventDropsWhenQueueFull(t *testing.T) {
	c, _, fp := callerRig(t)
	fp.handler = func(protocol.Request) (any, string) {
		<-fp.hold
		return nil, ""
	}
	start := time.Now()
	for i := 0; i < 100; i++ {
		c.Event("probe", protocol.EventNotice{Kind: protocol.EventAlertFired, Time: int64(i)})
	}
	if time.Since(start) > 200*time.Millisecond {
		t.Fatal("Event blocked")
	}
	if d := c.EventsDropped("probe"); d < 36 {
		t.Fatalf("dropped %d", d)
	}
	c.Stop("probe")
}

func TestEventDelivered(t *testing.T) {
	c, _, fp := callerRig(t)
	got := make(chan protocol.EventNotice, 4)
	fp.handler = func(req protocol.Request) (any, string) {
		var n protocol.EventNotice
		_ = json.Unmarshal(req.Params, &n)
		got <- n
		return map[string]any{}, ""
	}
	c.Event("probe", protocol.EventNotice{Kind: protocol.EventConfigChanged, Time: 5})
	select {
	case n := <-got:
		if n.Kind != protocol.EventConfigChanged || n.Time != 5 {
			t.Fatalf("%+v", n)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("event not delivered")
	}
	c.Stop("probe")
}

func TestCallerRejectsWrongPluginHello(t *testing.T) {
	c, _, fp := callerRig(t)
	fp.badHello = true
	if err := c.Call(context.Background(), "probe", protocol.CallRenderSlot, protocol.SlotRequest{}, nil, time.Second); err == nil {
		t.Fatal("accepted wrong hello")
	}
	fp.badHello = false
	fp.tok = "other"
	err := c.Call(context.Background(), "probe", protocol.CallRenderSlot, protocol.SlotRequest{}, nil, time.Second)
	if err == nil || !strings.Contains(err.Error(), "bad token") {
		t.Fatalf("%v", err)
	}
}

func TestCallerNotRunning(t *testing.T) {
	inv := newFakeInv()
	c := NewCaller(func() plugin.Inventory { return inv })
	if err := c.Call(context.Background(), "ghost", protocol.CallRenderSlot, nil, nil, time.Second); !errors.Is(err, protocol.ErrNotRunning) {
		t.Fatalf("%v", err)
	}
	inv.setEndpoint("ghost", filepath.Join(sockDir(t), "none.sock"), "t")
	if err := c.Call(context.Background(), "ghost", protocol.CallRenderSlot, nil, nil, time.Second); !errors.Is(err, protocol.ErrNotRunning) {
		t.Fatalf("dead socket: %v", err)
	}
}

func TestEventPumpSurvivesPanic(t *testing.T) {
	_, records := withJournal(t)
	c, _, fp := callerRig(t)
	got := make(chan protocol.EventNotice, 4)
	fp.handler = func(req protocol.Request) (any, string) {
		var n protocol.EventNotice
		_ = json.Unmarshal(req.Params, &n)
		got <- n
		return map[string]any{}, ""
	}
	var calls atomic.Int32
	c.helloed = func(string) bool {
		if calls.Add(1) == 1 {
			panic("pump boom")
		}
		return true
	}
	c.Event("probe", protocol.EventNotice{Kind: protocol.EventConfigChanged, Time: 1})
	c.Event("probe", protocol.EventNotice{Kind: protocol.EventConfigChanged, Time: 2})
	select {
	case n := <-got:
		if n.Time != 2 {
			t.Fatalf("%+v", n)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("events stopped after a panic")
	}
	c.Stop("probe")
	var panics int
	for _, r := range records() {
		if r.Component == "plugins:events" && r.Stack != "" {
			panics++
		}
	}
	if panics != 1 {
		t.Fatalf("panic records = %d, want 1: %+v", panics, records())
	}
}
