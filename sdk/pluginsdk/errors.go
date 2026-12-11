package pluginsdk

import (
	"context"
	"fmt"
	"maps"
	"runtime"
	"runtime/debug"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const (
	maxReportsInFlight = 8
	reportTimeout      = 2 * time.Second
)

var sdkPrefix = func() string {
	pc, _, _, _ := runtime.Caller(0)
	name := runtime.FuncForPC(pc).Name()
	slash := strings.LastIndex(name, "/")
	return name[:slash+strings.Index(name[slash:], ".")+1]
}()

// ReportError sends err and fields to the host's error journal in the background; a nil err does nothing, and a report the host refuses or does not take within 2 s is dropped.
func (p *Plugin) ReportError(err error, fields map[string]string) {
	if err == nil {
		return
	}
	p.sendReport(protocol.ErrorReport{Message: errorMessage(err), Fields: maps.Clone(fields)})
}

func errorMessage(err error) (msg string) {
	defer func() {
		if recover() != nil {
			msg = fmt.Sprintf("%T: Error panicked", err)
		}
	}()
	return err.Error()
}

// JournalErrors returns the newest error groups in the host's error journal; it needs errors.read and host_api ^1.4.
func (p *Plugin) JournalErrors(q protocol.ErrorsQuery) (protocol.ErrorsResponse, error) {
	var out protocol.ErrorsResponse
	err := p.hostCall(protocol.MethodErrors, q, &out)
	return out, err
}

// JournalError returns one error group with its stack and recent occurrences; it needs errors.read and host_api ^1.4.
func (p *Plugin) JournalError(errID string) (protocol.ErrorDetail, error) {
	var out protocol.ErrorDetail
	err := p.hostCall(protocol.MethodError, protocol.ErrorRequest{ErrID: errID}, &out)
	return out, err
}

func (p *Plugin) reportPanic(r any, method string) {
	p.sendReport(protocol.ErrorReport{
		Message: fmt.Sprintf("panic: %v", r),
		Stack:   cutStack(debug.Stack()),
		Frame:   panicFrame(),
		Fields:  map[string]string{"call": method},
	})
}

func (p *Plugin) sendReport(r protocol.ErrorReport) {
	defer func() { _ = recover() }()
	h, err := p.hostConn()
	if err != nil || p.reports == nil {
		return
	}
	select {
	case p.reports <- struct{}{}:
	default:
		p.dropReport()
		return
	}
	if !p.admitReport(&r) {
		<-p.reports
		return
	}
	go func() {
		defer func() {
			_ = recover()
			<-p.reports
		}()
		ctx, cancel := context.WithTimeout(context.Background(), reportTimeout)
		defer cancel()
		_ = h.oneShot(ctx, protocol.MethodReportError, r, nil)
	}()
}

func (p *Plugin) admitReport(r *protocol.ErrorReport) bool {
	now := time.Now()
	if p.reportClock != nil {
		now = p.reportClock()
	}
	p.rl.mu.Lock()
	defer p.rl.mu.Unlock()
	if now.Sub(p.rl.start) >= time.Minute {
		p.rl.start, p.rl.sent = now, 0
	}
	if p.rl.sent >= protocol.ErrorReportsPerMinute {
		p.rl.dropped++
		return false
	}
	p.rl.sent++
	if p.rl.dropped > 0 {
		if r.Fields == nil {
			r.Fields = map[string]string{}
		}
		r.Fields["reports_dropped"] = strconv.Itoa(p.rl.dropped)
		p.rl.dropped = 0
	}
	return true
}

func (p *Plugin) dropReport() {
	p.rl.mu.Lock()
	p.rl.dropped++
	p.rl.mu.Unlock()
}

type reportLimit struct {
	mu      sync.Mutex
	start   time.Time
	sent    int
	dropped int
}

func cutStack(b []byte) string {
	if len(b) > protocol.MaxErrorStack {
		b = b[:protocol.MaxErrorStack]
		i := len(b) - 1
		for i > 0 && i > len(b)-utf8.UTFMax && !utf8.RuneStart(b[i]) {
			i--
		}
		if !utf8.FullRune(b[i:]) {
			b = b[:i]
		}
	}
	return string(b)
}

func panicFrame() string {
	pcs := make([]uintptr, 64)
	frames := runtime.CallersFrames(pcs[:runtime.Callers(2, pcs)])
	for {
		f, more := frames.Next()
		if f.Function != "" && !strings.HasPrefix(f.Function, "runtime.") && !strings.HasPrefix(f.Function, sdkPrefix) {
			return f.Function
		}
		if !more {
			return ""
		}
	}
}
