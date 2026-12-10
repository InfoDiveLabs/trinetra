package pluginsdk

import (
	"context"
	"fmt"
	"runtime"
	"runtime/debug"
	"strings"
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
	p.sendReport(protocol.ErrorReport{Message: err.Error(), Fields: fields})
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
