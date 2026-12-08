package main

import (
	"fmt"
	"strings"
	"time"
)

const (
	maxNotifyTitle = 200
	maxNotifyBody  = 15 << 10
	singleMovers   = 5
	singleEvents   = 5
	combinedMovers = 3
	combinedEvents = 3
	notifyPageHint = "Charts and the full list are on the Correlate page in the web UI."
	nothingMoved   = "No series moved by 3 or more robust deviations."
)

func (a *app) setNotify(on bool) {
	a.mu.Lock()
	defer a.mu.Unlock()
	a.notifyOn = on
	if !on {
		a.notifyQ = nil
		delete(a.problems, "notify")
	}
}

// flushNotify sends the queued reports as one message, at most one per minute and notifyPerHour per hour.
func (a *app) flushNotify(now time.Time) {
	a.mu.Lock()
	if !a.notifyOn || len(a.notifyQ) == 0 {
		a.mu.Unlock()
		return
	}
	keep := a.notifySent[:0]
	for _, t := range a.notifySent {
		if now.Sub(t) < time.Hour {
			keep = append(keep, t)
		}
	}
	a.notifySent = keep
	if n := len(keep); n >= notifyPerHour || (n > 0 && now.Sub(keep[n-1]) < notifyGap) {
		a.mu.Unlock()
		return
	}
	batch := a.notifyQ
	a.notifyQ = nil
	a.mu.Unlock()

	title, body, sev := notifyMessage(batch)
	err := a.send(title, body, sev)
	if err == nil {
		a.mu.Lock()
		a.notifySent = append(a.notifySent, now)
		a.mu.Unlock()
	}
	a.setProblem("notify", err)
	if err != nil {
		a.p.Logf("warn", "notify: %v", err)
	}
}

func severityRank(s string) int {
	switch s {
	case "critical":
		return 2
	case "info":
		return 0
	}
	return 1
}

var severityNames = [...]string{"info", "warning", "critical"}

func reportName(r Report) string {
	if r.Title != "" {
		return r.Title
	}
	return r.Key
}

func notifyMessage(rs []Report) (title, body, severity string) {
	rank := 0
	for _, r := range rs {
		rank = max(rank, severityRank(r.Severity))
	}
	severity = severityNames[rank]
	var b strings.Builder
	if len(rs) == 1 {
		title = "What changed: " + reportName(rs[0])
		writeReport(&b, rs[0], singleMovers, singleEvents)
	} else {
		names := make([]string, len(rs))
		for i, r := range rs {
			names[i] = reportName(r)
		}
		title = fmt.Sprintf("What changed: %d alerts (%s)", len(rs), strings.Join(names, ", "))
		for _, r := range rs {
			fmt.Fprintf(&b, "%s (%s)\n", reportName(r), clock(r.Fired))
			writeReport(&b, r, combinedMovers, combinedEvents)
			b.WriteString("\n")
		}
	}
	b.WriteString(notifyPageHint)
	body = b.String()
	if len(body) > maxNotifyBody {
		body = truncateUTF8(body, maxNotifyBody) + "..."
	}
	return truncateUTF8(title, maxNotifyTitle), body, severity
}

func writeReport(b *strings.Builder, r Report, maxMovers, maxEvents int) {
	if len(r.Movers) == 0 && len(r.Events) == 0 {
		b.WriteString(nothingMoved + "\n")
		return
	}
	if len(r.Movers) > 0 {
		b.WriteString("Top movers:\n")
		for i, m := range r.Movers {
			if i == maxMovers {
				break
			}
			fmt.Fprintf(b, "- %s: z %+.1f, usual %s, peak %s\n", m.Metric, m.Z, num(m.Baseline), num(m.Peak))
		}
	}
	if len(r.Events) > 0 {
		b.WriteString("Container events:\n")
		for i, e := range r.Events {
			if i == maxEvents {
				break
			}
			fmt.Fprintf(b, "- %s: %s\n", e.Name, e.What)
		}
	}
}

func truncateUTF8(s string, n int) string {
	if len(s) <= n {
		return s
	}
	for n > 0 && s[n]&0xC0 == 0x80 {
		n--
	}
	return s[:n]
}
