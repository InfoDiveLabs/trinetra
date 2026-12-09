package pluginhost

import (
	"errors"
	"fmt"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/InfoDiveLabs/trinetra/sdk/protocol"
)

const (
	reportWindow = time.Hour
	reportKeyEnd = ".report"
)

// Reports validates, rate-limits and hands plugin reports to the core delivery path.
type Reports struct {
	deliver func(AlertOut)
	now     func() time.Time
	mu      sync.Mutex
	sent    map[string][]time.Time
}

func (r *Reports) forget(id string) {
	r.mu.Lock()
	delete(r.sent, id)
	r.mu.Unlock()
}

// NewReports returns Reports delivering through deliver.
func NewReports(deliver func(AlertOut), now func() time.Time) *Reports {
	if now == nil {
		now = time.Now
	}
	return &Reports{deliver: deliver, now: now, sent: map[string][]time.Time{}}
}

// Send delivers one report from id, at most plugin.NotifyPerHour per hour.
func (r *Reports) Send(id string, req protocol.NotifyRequest) error {
	if n := utf8.RuneCountInString(req.Title); n < 1 || n > protocol.MaxNotifyTitleRunes {
		return fmt.Errorf("notify title must be 1-%d characters", protocol.MaxNotifyTitleRunes)
	}
	if len(req.Body) > protocol.MaxNotifyBody {
		return fmt.Errorf("notify body is larger than %d bytes", protocol.MaxNotifyBody)
	}
	switch req.Severity {
	case "info", "warning", "critical":
	default:
		return fmt.Errorf("notify severity %q must be info, warning or critical", req.Severity)
	}
	now := r.now()
	r.mu.Lock()
	recent := r.sent[id][:0:0]
	for _, t := range r.sent[id] {
		if now.Sub(t) < reportWindow {
			recent = append(recent, t)
		}
	}
	if len(recent) >= protocol.NotifyPerHour {
		r.sent[id] = recent
		r.mu.Unlock()
		return errors.New("notify rate limit: 6 per hour")
	}
	r.sent[id] = append(recent, now)
	r.mu.Unlock()
	r.deliver(AlertOut{Key: alertKeyPrefix + id + reportKeyEnd, Title: req.Title, Body: req.Body, Severity: req.Severity,
		Kind: "report", Source: alertSource(id), Time: now.Unix()})
	return nil
}
