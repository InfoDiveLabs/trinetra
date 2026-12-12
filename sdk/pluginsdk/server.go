package pluginsdk

import (
	"bufio"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"sync"
	"time"

	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const (
	serverHelloTimeout = 10 * time.Second
	serverIdleTimeout  = 2 * time.Minute
)

var serveTimeout = protocol.CapCallTimeout - 500*time.Millisecond

type connSet struct {
	mu sync.Mutex
	m  map[net.Conn]struct{}
}

func (s *connSet) add(c net.Conn) {
	s.mu.Lock()
	if s.m == nil {
		s.m = map[net.Conn]struct{}{}
	}
	s.m[c] = struct{}{}
	s.mu.Unlock()
}

func (s *connSet) remove(c net.Conn) {
	s.mu.Lock()
	delete(s.m, c)
	s.mu.Unlock()
}

func (s *connSet) closeAll() {
	s.mu.Lock()
	for c := range s.m {
		c.Close()
	}
	s.mu.Unlock()
}

func (p *Plugin) serve(ctx context.Context, ln net.Listener, token string) {
	var conns connSet
	var wg sync.WaitGroup
	go func() {
		<-ctx.Done()
		ln.Close()
		conns.closeAll()
	}()
	for {
		c, err := ln.Accept()
		if err != nil {
			break
		}
		conns.add(c)
		wg.Add(1)
		go func() {
			defer wg.Done()
			defer conns.remove(c)
			defer c.Close()
			p.serveConn(ctx, c, token)
		}()
	}
	wg.Wait()
}

func (p *Plugin) serveConn(ctx context.Context, c net.Conn, token string) {
	r := bufio.NewReader(c)
	_ = c.SetReadDeadline(time.Now().Add(serverHelloTimeout))
	var h protocol.Hello
	if err := protocol.ReadFrame(r, &h); err != nil {
		return
	}
	if h.Hello != protocol.PluginHelloMagic || h.Version != protocol.PluginProtocolVersion ||
		token == "" || subtle.ConstantTimeCompare([]byte(h.Token), []byte(token)) != 1 {
		_ = protocol.WriteFrame(c, protocol.Response{Error: "plugin: invalid hello or token"})
		return
	}
	if err := protocol.WriteFrame(c, protocol.Hello{Hello: protocol.PluginHelloMagic, Version: protocol.PluginProtocolVersion}); err != nil {
		return
	}
	for {
		_ = c.SetReadDeadline(time.Now().Add(serverIdleTimeout))
		var req protocol.Request
		if err := protocol.ReadFrame(r, &req); err != nil {
			return
		}
		resp := protocol.Response{ID: req.ID}
		result, err := p.dispatch(ctx, req)
		if err != nil {
			resp.Error = err.Error()
		} else if b, merr := json.Marshal(result); merr != nil {
			resp.Error = merr.Error()
		} else {
			resp.OK, resp.Result = true, b
		}
		_ = c.SetWriteDeadline(time.Now().Add(serverIdleTimeout))
		if err := protocol.WriteFrame(c, resp); err != nil {
			if errors.Is(err, protocol.ErrTooLarge) {
				_ = protocol.WriteFrame(c, protocol.Response{ID: req.ID, Error: protocol.ErrTooLarge.Error()})
				continue
			}
			return
		}
	}
}

func (p *Plugin) dispatch(ctx context.Context, req protocol.Request) (res any, err error) {
	defer func() {
		if r := recover(); r != nil {
			res, err = nil, fmt.Errorf("plugin handler panic: %v", r)
			p.reportPanic(r, req.Method)
		}
	}()
	switch req.Method {
	case protocol.CallRenderSlot:
		var sr protocol.SlotRequest
		if err := json.Unmarshal(req.Params, &sr); err != nil {
			return nil, err
		}
		p.mu.Lock()
		f := p.slots[sr.SlotID]
		p.mu.Unlock()
		if f == nil {
			return nil, fmt.Errorf("no handler for slot %q", sr.SlotID)
		}
		cctx, cancel := context.WithTimeout(ctx, protocol.RenderSlotTimeout)
		defer cancel()
		ws, state, err := f(cctx, sr)
		if err != nil {
			return nil, err
		}
		return protocol.RenderResult{Widgets: resolveLocal(ws, p.Hello().PluginID), State: state}, nil
	case protocol.CallRenderRows:
		var rr protocol.RowsRequest
		if err := json.Unmarshal(req.Params, &rr); err != nil {
			return nil, err
		}
		p.mu.Lock()
		f := p.rows[rr.SlotID]
		p.mu.Unlock()
		if f == nil {
			return protocol.RowsResult{Cells: map[string]protocol.Cell{}}, nil
		}
		cctx, cancel := context.WithTimeout(ctx, protocol.RenderRowsTimeout)
		defer cancel()
		cells, err := f(cctx, rr)
		if cctx.Err() == context.DeadlineExceeded {
			return nil, fmt.Errorf("%w: the handler ran past %v", protocol.ErrDeadline, protocol.RenderRowsTimeout)
		}
		if err != nil {
			return nil, err
		}
		if cells == nil {
			cells = map[string]protocol.Cell{}
		}
		return protocol.RowsResult{Cells: cells}, nil
	case protocol.CallInvokeAction:
		var ar protocol.ActionRequest
		if err := json.Unmarshal(req.Params, &ar); err != nil {
			return nil, err
		}
		p.mu.Lock()
		f := p.actions[ar.Action]
		p.mu.Unlock()
		if f == nil {
			return nil, fmt.Errorf("no handler for action %q", ar.Action)
		}
		cctx, cancel := context.WithTimeout(ctx, protocol.InvokeActionTimeout)
		defer cancel()
		out, err := f(cctx, ar)
		if err != nil {
			return nil, err
		}
		out.Widgets = resolveLocal(out.Widgets, p.Hello().PluginID)
		return out, nil
	case protocol.CallValidateConfig:
		var vr protocol.ValidateConfigRequest
		if err := json.Unmarshal(req.Params, &vr); err != nil {
			return nil, err
		}
		p.mu.Lock()
		f := p.validate
		p.mu.Unlock()
		if f == nil {
			return protocol.ValidateConfigResult{}, nil
		}
		return protocol.ValidateConfigResult{Errors: f(Config{Values: vr.Values})}, nil
	case protocol.CallDeliver:
		var dr protocol.DeliverRequest
		if err := json.Unmarshal(req.Params, &dr); err != nil {
			return nil, err
		}
		p.mu.Lock()
		f := p.deliver[dr.Kind]
		p.mu.Unlock()
		if f == nil {
			return nil, fmt.Errorf("no handler for channel kind %q", dr.Kind)
		}
		cctx, cancel := context.WithTimeout(ctx, protocol.DeliverTimeout)
		defer cancel()
		if err := f(cctx, dr.Settings, dr.Alert); err != nil {
			return nil, err
		}
		return protocol.DeliverResponse{}, nil
	case protocol.CallServe:
		var sr protocol.ServeRequest
		if err := json.Unmarshal(req.Params, &sr); err != nil {
			return nil, err
		}
		p.mu.Lock()
		f := p.served[serveKey(sr.Capability, sr.Method)]
		p.mu.Unlock()
		if f == nil {
			return nil, errors.New("method not served")
		}
		cctx, cancel := context.WithTimeout(ctx, serveTimeout)
		defer cancel()
		out, err := f(cctx, sr.CallerID, sr.Request)
		if err != nil {
			if cctx.Err() == context.DeadlineExceeded {
				return nil, fmt.Errorf("%w: the handler ran past %v", protocol.ErrDeadline, serveTimeout)
			}
			return nil, err
		}
		b, err := json.Marshal(out)
		if err != nil {
			return nil, err
		}
		return protocol.ServeResponse{Response: b}, nil
	case protocol.CallOnEvent:
		var n protocol.EventNotice
		if err := json.Unmarshal(req.Params, &n); err != nil {
			return nil, err
		}
		p.mu.Lock()
		f := p.event
		p.mu.Unlock()
		if f != nil {
			f(n)
		}
		return struct{}{}, nil
	}
	return nil, fmt.Errorf("unknown method %q", req.Method)
}
