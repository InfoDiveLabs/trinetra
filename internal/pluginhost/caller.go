package pluginhost

import (
	"bufio"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"os"
	"sync"
	"sync/atomic"
	"time"

	"github.com/InfoDiveLabs/trinetra/internal/plugin"
	"github.com/InfoDiveLabs/trinetra/internal/safego"
	"github.com/InfoDiveLabs/trinetra/sdk/manifest"
	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

type pstate struct {
	sem      chan struct{}
	serveSem chan struct{}
	mu       sync.Mutex
	queue    []protocol.EventNotice
	pending  int
	wake     chan struct{}
	stop     chan struct{}
	started  bool
	dropped  atomic.Int64
}

// Caller makes core-to-plugin calls over each plugin's own socket.
type Caller struct {
	inventory      func() plugin.Inventory
	deliverTimeout time.Duration
	capTimeout     time.Duration
	helloed        func(id string) bool
	mu             sync.Mutex
	plugins        map[string]*pstate
}

// NewCaller returns a Caller resolving endpoints through inv.
func NewCaller(inv func() plugin.Inventory) *Caller {
	return &Caller{inventory: inv, deliverTimeout: protocol.DeliverTimeout, capTimeout: protocol.CapCallTimeout, plugins: map[string]*pstate{}}
}

func (c *Caller) state(id string) *pstate {
	c.mu.Lock()
	defer c.mu.Unlock()
	s := c.plugins[id]
	if s == nil {
		s = &pstate{sem: make(chan struct{}, protocol.MaxInflightCalls), serveSem: make(chan struct{}, protocol.MaxServeInflight), wake: make(chan struct{}, 1), stop: make(chan struct{})}
		c.plugins[id] = s
	}
	return s
}

type callReply struct {
	Hello   string          `json:"hello"`
	Version int             `json:"version"`
	OK      bool            `json:"ok"`
	Result  json.RawMessage `json:"result"`
	Error   string          `json:"error"`
}

// remoteError is an error the plugin itself returned for a call.
type remoteError struct{ msg string }

func (e *remoteError) Error() string { return e.msg }

// Call dials id's socket, says hello with its token, sends one request and decodes the reply within timeout.
func (c *Caller) Call(ctx context.Context, id, method string, params, result any, timeout time.Duration) error {
	return c.call(ctx, id, method, params, result, timeout, false)
}

func (c *Caller) call(ctx context.Context, id, method string, params, result any, timeout time.Duration, serve bool) error {
	var inv plugin.Inventory
	if c.inventory != nil {
		inv = c.inventory()
	}
	if inv == nil {
		return protocol.ErrNotRunning
	}
	if c.helloed != nil && !c.helloed(id) {
		return fmt.Errorf("%w: %s has not completed hello", protocol.ErrNotRunning, id)
	}
	sock, tok, ok := inv.Endpoint(id)
	if !ok || sock == "" {
		return fmt.Errorf("%w: %s", protocol.ErrNotRunning, id)
	}
	s := c.state(id)
	sem := s.sem
	if serve {
		sem = s.serveSem
	}
	select {
	case sem <- struct{}{}:
		defer func() { <-sem }()
	default:
		return fmt.Errorf("%w: %s", protocol.ErrBusy, id)
	}
	ctx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	wantUID := 0
	if rec, ok := inv.Get(id); ok {
		wantUID = rec.SandboxUID
	}
	err := c.roundTrip(ctx, sock, tok, wantUID, method, params, result)
	if err != nil && (errors.Is(ctx.Err(), context.DeadlineExceeded) || errors.Is(err, os.ErrDeadlineExceeded)) && !errors.Is(err, protocol.ErrTooLarge) {
		return fmt.Errorf("%w: %s.%s after %v", protocol.ErrDeadline, id, method, timeout)
	}
	return err
}

func (c *Caller) roundTrip(ctx context.Context, sock, tok string, wantUID int, method string, params, result any) error {
	var d net.Dialer
	conn, err := d.DialContext(ctx, "unix", sock)
	if err != nil {
		return fmt.Errorf("%w: %v", protocol.ErrNotRunning, err)
	}
	defer conn.Close()
	if wantUID > 0 {
		if err := verifyPeerUID(conn, wantUID); err != nil {
			return fmt.Errorf("%w: %v", protocol.ErrNotRunning, err)
		}
	}
	if dl, ok := ctx.Deadline(); ok {
		_ = conn.SetDeadline(dl)
	}
	done := make(chan struct{})
	defer close(done)
	safego.Once("plugins:call", func(context.Context) {
		select {
		case <-ctx.Done():
			_ = conn.SetDeadline(time.Unix(1, 0))
		case <-done:
		}
	})
	r := bufio.NewReader(conn)
	if err := protocol.WriteFrame(conn, protocol.Hello{Hello: protocol.PluginHelloMagic, Version: protocol.PluginProtocolVersion, Token: tok}); err != nil {
		return err
	}
	var hr callReply
	if err := protocol.ReadFrame(r, &hr); err != nil {
		return err
	}
	if hr.Hello != protocol.PluginHelloMagic || hr.Version != protocol.PluginProtocolVersion {
		if hr.Error != "" {
			return fmt.Errorf("plugin refused hello: %s", hr.Error)
		}
		return fmt.Errorf("unexpected plugin hello %q version %d", hr.Hello, hr.Version)
	}
	raw, err := json.Marshal(params)
	if err != nil {
		return err
	}
	if err := protocol.WriteFrame(conn, protocol.Request{ID: 1, Method: method, Params: raw}); err != nil {
		return err
	}
	var resp callReply
	if err := protocol.ReadFrame(r, &resp); err != nil {
		return err
	}
	if resp.Error != "" || !resp.OK {
		msg := resp.Error
		if msg == "" {
			msg = "plugin call failed"
		}
		return &remoteError{msg: msg}
	}
	if result != nil && len(resp.Result) > 0 {
		return json.Unmarshal(resp.Result, result)
	}
	return nil
}

// RenderSlot asks id to render a slot.
func (c *Caller) RenderSlot(ctx context.Context, id string, req protocol.SlotRequest) (protocol.RenderResult, error) {
	var out protocol.RenderResult
	err := c.Call(ctx, id, protocol.CallRenderSlot, req, &out, protocol.RenderSlotTimeout)
	return out, err
}

// RenderRows asks id for one column slot's cells.
func (c *Caller) RenderRows(ctx context.Context, id string, req protocol.RowsRequest) (protocol.RowsResult, error) {
	var out protocol.RowsResult
	err := c.Call(ctx, id, protocol.CallRenderRows, req, &out, protocol.RenderRowsTimeout)
	return out, err
}

// InvokeAction runs one of id's actions.
func (c *Caller) InvokeAction(ctx context.Context, id string, req protocol.ActionRequest) (protocol.ActionResult, error) {
	var out protocol.ActionResult
	err := c.Call(ctx, id, protocol.CallInvokeAction, req, &out, protocol.InvokeActionTimeout)
	return out, err
}

// ValidateConfig asks id to validate proposed config values.
func (c *Caller) ValidateConfig(ctx context.Context, id string, values map[string]json.RawMessage) (manifest.FieldErrors, error) {
	var out protocol.ValidateConfigResult
	if err := c.Call(ctx, id, protocol.CallValidateConfig, protocol.ValidateConfigRequest{Values: values}, &out, protocol.ValidateConfigTimeout); err != nil {
		return nil, err
	}
	if len(out.Errors) == 0 {
		return nil, nil
	}
	return manifest.FieldErrors(out.Errors), nil
}

// Deliver asks id to deliver one alert through a channel kind it declared; id must be enabled and hold alerts.deliver.
func (c *Caller) Deliver(ctx context.Context, id string, req protocol.DeliverRequest) error {
	if len(req.Alert.Body) > protocol.MaxDeliverBody {
		return fmt.Errorf("%w: alert body is larger than %d bytes", protocol.ErrTooLarge, protocol.MaxDeliverBody)
	}
	var inv plugin.Inventory
	if c.inventory != nil {
		inv = c.inventory()
	}
	if inv == nil {
		return protocol.ErrNotRunning
	}
	p, ok := inv.Get(id)
	if !ok || p.State != plugin.StateEnabled {
		return fmt.Errorf("%w: %s is not enabled", protocol.ErrNotRunning, id)
	}
	if len(manifest.Missing(p.Granted, []manifest.Permission{manifest.PermAlertsDeliver})) > 0 {
		return fmt.Errorf("%w: %s lacks %s", protocol.ErrPermissionDenied, id, manifest.PermAlertsDeliver)
	}
	return c.Call(ctx, id, protocol.CallDeliver, req, &protocol.DeliverResponse{}, c.deliverTimeout)
}

// Serve asks provider to run one contracted service call on its own pool, never the one RenderSlot and Deliver use.
func (c *Caller) Serve(ctx context.Context, provider string, req protocol.ServeRequest) (json.RawMessage, error) {
	var out protocol.ServeResponse
	if err := c.call(ctx, provider, protocol.CallServe, req, &out, c.capTimeout, true); err != nil {
		return nil, err
	}
	return out.Response, nil
}

// Event enqueues a notice for id, dropping it when the queue is full; it never blocks.
func (c *Caller) Event(id string, n protocol.EventNotice) {
	s := c.state(id)
	s.mu.Lock()
	if s.pending >= protocol.EventQueueSize {
		s.mu.Unlock()
		s.dropped.Add(1)
		return
	}
	s.pending++
	s.queue = append(s.queue, n)
	if !s.started {
		s.started = true
		safego.Once("plugins:events", func(context.Context) { c.pump(id, s) })
	}
	s.mu.Unlock()
	select {
	case s.wake <- struct{}{}:
	default:
	}
}

func (c *Caller) pump(id string, s *pstate) {
	for {
		s.mu.Lock()
		if len(s.queue) == 0 {
			s.mu.Unlock()
			select {
			case <-s.wake:
				continue
			case <-s.stop:
				return
			}
		}
		n := s.queue[0]
		s.queue = s.queue[1:]
		s.mu.Unlock()
		select {
		case <-s.stop:
			return
		default:
		}
		c.deliver(id, n)
		s.mu.Lock()
		s.pending--
		s.mu.Unlock()
	}
}

func (c *Caller) deliver(id string, n protocol.EventNotice) {
	defer safego.Catch("plugins:events", nil)
	_ = c.Call(context.Background(), id, protocol.CallOnEvent, n, nil, protocol.OnEventTimeout)
}

// EventsDropped returns how many events for id were dropped on a full queue.
func (c *Caller) EventsDropped(id string) int64 { return c.state(id).dropped.Load() }

// Stop discards id's queued events and ends its delivery goroutine.
func (c *Caller) Stop(id string) {
	c.mu.Lock()
	s := c.plugins[id]
	delete(c.plugins, id)
	c.mu.Unlock()
	if s == nil {
		return
	}
	s.mu.Lock()
	s.queue, s.pending = nil, 0
	s.mu.Unlock()
	close(s.stop)
}
